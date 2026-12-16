package git

import (
	"bytes"
	"context"
	stderrors "errors"
	"fmt"
	"io"
	"iter"
	"strings"
	"sync"
	"sync/atomic"
	"text/template"

	"github.com/go-git/go-git/v6"
	"github.com/go-git/go-git/v6/plumbing"
	"github.com/go-git/go-git/v6/plumbing/storer"

	"go.flipt.io/flipt/errors"
	"go.flipt.io/flipt/internal/config"
	"go.flipt.io/flipt/internal/names"
	serverenvs "go.flipt.io/flipt/internal/server/environments"
	"go.flipt.io/flipt/internal/storage"
	evaluation "go.flipt.io/flipt/internal/storage/environments/evaluation"
	environmentsfs "go.flipt.io/flipt/internal/storage/environments/fs"
	storagefs "go.flipt.io/flipt/internal/storage/fs"
	storagegit "go.flipt.io/flipt/internal/storage/git"
	rpcenvironments "go.flipt.io/flipt/rpc/v2/environments"
	rpcevaluation "go.flipt.io/flipt/rpc/v2/evaluation"
	"go.uber.org/zap"
	"google.golang.org/protobuf/proto"
)

var (
	_ serverenvs.Environment = (*Environment)(nil)
	_ storagegit.Subscriber  = (*Environment)(nil)
)

// Environment is an implementation of the configuration servers Environment interface
// which is backed by a Git repository.
// The repository could be in-memory or on-disk and optionally may push
// to some upstream remote.
type Environment struct {
	logger *zap.Logger

	cfg             *config.EnvironmentConfig
	serverTemplates config.TemplatesConfig
	repo            *storagegit.Repository
	storage         environmentsfs.Storage

	mu            sync.RWMutex
	branches      map[string]*Environment
	refs          map[string]string
	currentBranch string
	base          string
	head          plumbing.Hash
	snap          atomic.Pointer[storagefs.Snapshot]
	publisher     evaluation.SnapshotPublisher

	snapshotReady atomic.Bool
	readyReporter serverenvs.SnapshotReadyReporter
}

// EnvironmentOption configures an Environment.
type EnvironmentOption func(*Environment)

// WithSnapshotReadyReporter attaches a reporter notified (event-driven)
// whenever the environment successfully builds its evaluation snapshot.
// Branched environments should leave the reporter nil.
func WithSnapshotReadyReporter(r serverenvs.SnapshotReadyReporter) EnvironmentOption {
	return func(e *Environment) {
		e.readyReporter = r
	}
}

// NewEnvironmentFromRepo takes a git repository and a set of typed resource storage implementations and exposes
// the controls necessary to get, list, put and delete both namespaces and their resources
// It optionally roots all changes to a target directory within the source repository
// Server-level templates can be provided via serverTemplates; these will be used
// as defaults when the repository config doesn't specify templates.
func NewEnvironmentFromRepo(
	ctx context.Context,
	logger *zap.Logger,
	cfg *config.EnvironmentConfig,
	repo *storagegit.Repository,
	storage environmentsfs.Storage,
	publisher evaluation.SnapshotPublisher,
	serverTemplates config.TemplatesConfig,
	opts ...EnvironmentOption,
) (_ *Environment, err error) {
	env := &Environment{
		logger:          logger,
		cfg:             cfg,
		serverTemplates: serverTemplates,
		repo:            repo,
		storage:         storage,
		refs:            map[string]string{},
		publisher:       publisher,
		currentBranch:   repo.GetDefaultBranch(),
		branches:        map[string]*Environment{},
	}
	for _, opt := range opts {
		opt(env)
	}
	env.snap.Store(storagefs.EmptySnapshot())

	// Build initial snapshot if repository has existing data
	// This ensures that existing data is loaded into the snapshot on restart
	if err := env.updateSnapshot(ctx); err != nil {
		// If snapshot building fails, log the error but don't fail environment creation
		// This maintains backward compatibility for empty repositories
		logger.Debug("failed to build initial snapshot", zap.Error(err))
	}

	return env, nil
}

func (e *Environment) Branches() []string {
	return []string{
		e.currentBranch,
		e.branchRef("*"),
	}
}

// branchPrefix returns the Git branch prefix under which Flipt stores the
// branches of this environment. The environment name is passed through
// names.RefSlug because Git does not permit some characters (for example
// spaces) in reference names. Names that are already valid are unchanged.
func (e *Environment) branchPrefix() string {
	return fmt.Sprintf("flipt/%s/", names.RefSlug(e.cfg.Name))
}

// branchRef returns the full Git branch name for a branch of this environment.
func (e *Environment) branchRef(branch string) string {
	return e.branchPrefix() + branch
}

func (e *Environment) Key() string {
	return e.cfg.Name
}

func (e *Environment) Default() bool {
	return e.cfg.Default
}

// HasSnapshot reports whether the environment has successfully built its
// evaluation snapshot at least once. Sticky: never reset on later failures.
func (e *Environment) HasSnapshot() bool {
	return e.snapshotReady.Load()
}

func (e *Environment) Repository() *storagegit.Repository {
	return e.repo
}

func (e *Environment) ServerTemplates() config.TemplatesConfig {
	return e.serverTemplates
}

func (e *Environment) Configuration() *rpcenvironments.EnvironmentConfiguration {
	var base *string
	if e.base != "" {
		base = &e.base
	}

	var remote *string
	if e.repo.GetRemote() != "" {
		remote = new(e.repo.GetRemote())
	}

	var directory *string
	if e.cfg.Directory != "" {
		directory = &e.cfg.Directory
	}

	var scm *rpcenvironments.SCM
	if e.cfg.SCM != nil {
		switch e.cfg.SCM.Type {
		case config.GitHubSCMType:
			scm = new(rpcenvironments.SCM_SCM_GITHUB)
		case config.GitLabSCMType:
			scm = new(rpcenvironments.SCM_SCM_GITLAB)
		case config.GiteaSCMType:
			scm = new(rpcenvironments.SCM_SCM_GITEA)
		case config.AzureSCMType:
			scm = new(rpcenvironments.SCM_SCM_AZURE)
		case config.BitBucketSCMType:
			scm = new(rpcenvironments.SCM_SCM_BITBUCKET)
		}
	}

	return &rpcenvironments.EnvironmentConfiguration{
		Ref:       e.currentBranch,
		Remote:    remote,
		Directory: directory,
		Base:      base,
		Scm:       scm,
	}
}

// Branch creates a new branch from the current environment and returns a new Environment
// that is backed by the new branch.
// The new Environment is added to the branches map and the current branch is updated.
func (e *Environment) Branch(ctx context.Context, branch string) (serverenvs.Environment, error) {
	name := strings.TrimSpace(strings.TrimPrefix(branch, e.branchPrefix()))

	if name == "" {
		// generate a name for the branched environment if no name is provided
		name = names.Random()
	}

	// the branch key is also a component of the Git branch name,
	// so it must only contain characters that Git permits
	name = names.RefSlug(name)

	var (
		branchName = e.branchRef(name)
		cfg        = *e.cfg
	)

	cfg.Name = name

	if err := e.repo.CreateBranchIfNotExists(ctx, branchName, storagegit.WithBase(e.currentBranch)); err != nil {
		return nil, err
	}

	env, err := NewEnvironmentFromRepo(
		ctx,
		e.logger,
		&cfg,
		e.repo,
		e.storage,
		evaluation.NoopPublisher, // TODO: we dont currently publish evaluation snapshots for branches
		e.serverTemplates,
	)
	if err != nil {
		return nil, err
	}

	env.currentBranch = branchName
	env.base = e.Key()
	if err := env.updateSnapshot(ctx); err != nil {
		return nil, err
	}

	e.mu.Lock()
	defer e.mu.Unlock()

	e.branches[cfg.Name] = env

	return env, nil
}

func (e *Environment) ListBranches(ctx context.Context) (*rpcenvironments.ListEnvironmentBranchesResponse, error) {
	e.mu.RLock()
	defer e.mu.RUnlock()

	iter, err := e.listBranchEnvs(ctx)
	if err != nil {
		return nil, err
	}

	branches := []*branchEnvConfig{}
	for cfg := range iter.All() {
		branches = append(branches, cfg)
	}

	if err := iter.Err(); err != nil {
		return nil, err
	}

	br := &rpcenvironments.ListEnvironmentBranchesResponse{}
	for _, cfg := range branches {
		br.Branches = append(br.Branches, &rpcenvironments.BranchEnvironment{
			Key:            cfg.Name,
			Ref:            cfg.branch,
			EnvironmentKey: e.cfg.Name,
		})
	}

	return br, nil
}

func (e *Environment) DeleteBranch(ctx context.Context, branch string) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	if err := e.repo.DeleteBranch(ctx, e.branchRef(branch)); err != nil {
		return err
	}

	delete(e.branches, branch)

	return nil
}

func (e *Environment) listBranchEnvs(_ context.Context) (*branchEnvIterator, error) {
	refs, err := e.repo.References()
	if err != nil {
		return nil, err
	}

	return &branchEnvIterator{
		logger: e.logger,
		refs:   refs,
		env:    e,
	}, nil
}

type branchEnvIterator struct {
	logger *zap.Logger
	refs   storer.ReferenceIter
	env    *Environment

	err error
}

type branchEnvConfig struct {
	*config.EnvironmentConfig
	branch string
}

func (e *branchEnvIterator) All() iter.Seq[*branchEnvConfig] {
	return iter.Seq[*branchEnvConfig](func(yield func(*branchEnvConfig) bool) {
		e.err = e.refs.ForEach(func(r *plumbing.Reference) error {
			branch := strings.TrimPrefix(r.Name().String(), "refs/remotes/origin/")

			// if one of our branches that we created
			if candidate, ok := strings.CutPrefix(branch, e.env.branchPrefix()); ok {
				// get the name of the environment from the branch name
				// e.g. flipt/my-env/my-branch -> my-env
				name, _, _ := strings.Cut(candidate, "/")
				cfg := *e.env.cfg
				cfg.Name = name

				if !yield(&branchEnvConfig{
					EnvironmentConfig: &cfg,
					branch:            branch,
				}) {
					return storer.ErrStop
				}
			}

			return nil
		})
	})
}

func (e *branchEnvIterator) Err() error {
	return e.err
}

func (e *Environment) Propose(ctx context.Context, base serverenvs.Environment, opts serverenvs.ProposalOptions) (*rpcenvironments.EnvironmentProposalDetails, error) {
	return nil, errors.ErrNotImplemented("Propose not implemented in non-commercial version")
}

func (e *Environment) ListBranchedChanges(ctx context.Context, base serverenvs.Environment) (*rpcenvironments.ListBranchedEnvironmentChangesResponse, error) {
	return nil, errors.ErrNotImplemented("ListBranchedChanges not implemented in non-commercial version")
}

func (e *Environment) GetNamespace(ctx context.Context, key string) (resp *rpcenvironments.NamespaceResponse, err error) {
	err = e.repo.View(ctx, e.currentBranch, func(hash plumbing.Hash, fs environmentsfs.Filesystem) error {
		ns, err := e.storage.GetNamespace(ctx, environmentsfs.SubFilesystem(fs, e.cfg.Directory), key)
		if err != nil {
			return err
		}

		resp = &rpcenvironments.NamespaceResponse{
			Namespace: ns,
			Revision:  hash.String(),
		}

		return nil
	})
	return
}

func (e *Environment) ListNamespaces(ctx context.Context) (resp *rpcenvironments.ListNamespacesResponse, err error) {
	err = e.repo.View(ctx, e.currentBranch, func(hash plumbing.Hash, fs environmentsfs.Filesystem) error {
		items, err := e.storage.ListNamespaces(ctx, environmentsfs.SubFilesystem(fs, e.cfg.Directory))
		if err != nil {
			return err
		}

		resp = &rpcenvironments.ListNamespacesResponse{
			Items:    items,
			Revision: hash.String(),
		}

		return nil
	})
	return
}

func (e *Environment) CreateNamespace(ctx context.Context, rev string, ns *rpcenvironments.Namespace) (string, error) {
	return e.updateNamespace(ctx, rev, func(fs environmentsfs.Filesystem) (storagefs.Change, error) {
		if err := e.storage.PutNamespace(ctx, fs, ns); err != nil {
			return storagefs.Change{}, err
		}

		return storagefs.Change{
			Verb:     storagefs.VerbCreate,
			Resource: storagefs.Resource{Type: serverenvs.NewResourceType("flipt.config", "Namespace"), Key: ns.Key},
			Value:    ns,
		}, nil
	})
}

func (e *Environment) UpdateNamespace(ctx context.Context, rev string, ns *rpcenvironments.Namespace) (string, error) {
	return e.updateNamespace(ctx, rev, func(fs environmentsfs.Filesystem) (storagefs.Change, error) {
		if err := e.storage.PutNamespace(ctx, fs, ns); err != nil {
			return storagefs.Change{}, err
		}

		return storagefs.Change{
			Verb:     storagefs.VerbUpdate,
			Resource: storagefs.Resource{Type: serverenvs.NewResourceType("flipt.config", "Namespace"), Key: ns.Key},
			Value:    ns,
		}, nil
	})
}

func (e *Environment) DeleteNamespace(ctx context.Context, rev, key string) (string, error) {
	return e.updateNamespace(ctx, rev, func(fs environmentsfs.Filesystem) (storagefs.Change, error) {
		if err := e.storage.DeleteNamespace(ctx, fs, key); err != nil {
			return storagefs.Change{}, err
		}

		return storagefs.Change{
			Verb:     storagefs.VerbDelete,
			Resource: storagefs.Resource{Type: serverenvs.NewResourceType("flipt.config", "Namespace"), Key: key},
		}, nil
	})
}

func (e *Environment) updateNamespace(ctx context.Context, rev string, fn func(environmentsfs.Filesystem) (storagefs.Change, error)) (string, error) {
	hash := plumbing.NewHash(rev)
	hash, err := e.repo.UpdateAndPush(ctx, e.currentBranch, func(src environmentsfs.Filesystem) (string, error) {
		// chroot our filesystem to the configured directory
		src = environmentsfs.SubFilesystem(src, e.cfg.Directory)

		conf, err := storagefs.GetConfig(e.logger, environmentsfs.ToFS(src), e.serverTemplates)
		if err != nil {
			return "", err
		}

		change, err := fn(src)
		if err != nil {
			return "", err
		}

		return e.messageForChanges(conf.Templates.CommitMessageTemplate, change)
	}, storagegit.UpdateIfHeadMatches(&hash))
	if err != nil {
		return "", err
	}

	return hash.String(), nil
}

func (e *Environment) View(ctx context.Context, typ serverenvs.ResourceType, fn serverenvs.ViewFunc) error {
	rstore, err := e.storage.Resource(typ)
	if err != nil {
		return fmt.Errorf("git storage view: %w", err)
	}

	if err := e.repo.View(ctx, e.currentBranch, func(hash plumbing.Hash, fs environmentsfs.Filesystem) error {
		return fn(ctx, &store{typ: typ, rstore: rstore, base: hash, fs: environmentsfs.SubFilesystem(fs, e.cfg.Directory)})
	}); err != nil {
		return err
	}

	return nil
}

func (e *Environment) Update(ctx context.Context, rev string, typ serverenvs.ResourceType, fn serverenvs.UpdateFunc) (_ string, err error) {
	defer func() {
		if err != nil {
			err = fmt.Errorf("resource type %q: %w", typ, err)
		}
	}()

	hash := plumbing.NewHash(rev)
	hash, err = e.repo.UpdateAndPush(ctx, e.currentBranch, func(src environmentsfs.Filesystem) (string, error) {
		rstore, err := e.storage.Resource(typ)
		if err != nil {
			return "", fmt.Errorf("git storage update: %w", err)
		}

		// chroot our filesystem to the configured directory
		src = environmentsfs.SubFilesystem(src, e.cfg.Directory)

		conf, err := storagefs.GetConfig(e.logger, environmentsfs.ToFS(src), e.serverTemplates)
		if err != nil {
			return "", err
		}

		store := &store{typ: typ, rstore: rstore, base: hash, fs: src}
		if err := fn(ctx, store); err != nil {
			return "", err
		}

		return e.messageForChanges(conf.Templates.CommitMessageTemplate, store.changes...)
	}, storagegit.UpdateIfHeadMatches(&hash))
	if err != nil {
		return "", err
	}

	return hash.String(), nil
}

func (e *Environment) messageForChanges(tmpl *template.Template, changes ...storagefs.Change) (string, error) {
	if len(changes) == 0 {
		return "", fmt.Errorf("committing and pushing: %w", git.ErrEmptyCommit)
	}

	buf := &bytes.Buffer{}
	if err := tmpl.Execute(buf, struct {
		Environment *config.EnvironmentConfig
		Changes     []storagefs.Change
	}{
		Environment: e.cfg,
		Changes:     changes,
	}); err != nil {
		return "", err
	}

	return buf.String(), nil
}

type store struct {
	typ    serverenvs.ResourceType
	rstore environmentsfs.ResourceStorage

	base    plumbing.Hash
	fs      environmentsfs.Filesystem
	changes []storagefs.Change
}

func (s *store) GetResource(ctx context.Context, namespace string, key string) (*rpcenvironments.ResourceResponse, error) {
	resource, err := s.rstore.GetResource(ctx, s.fs, namespace, key)
	if err != nil {
		return nil, err
	}

	return &rpcenvironments.ResourceResponse{
		Resource: resource,
		Revision: s.base.String(),
	}, nil
}

func (s *store) ListResources(ctx context.Context, namespace string) (*rpcenvironments.ListResourcesResponse, error) {
	rs, err := s.rstore.ListResources(ctx, s.fs, namespace)
	if err != nil {
		return nil, err
	}

	return &rpcenvironments.ListResourcesResponse{
		Resources: rs,
		Revision:  s.base.String(),
	}, nil
}

func (s *store) CreateResource(ctx context.Context, r *rpcenvironments.Resource) error {
	s.changes = append(s.changes, storagefs.Change{
		Verb: storagefs.VerbCreate,
		Resource: storagefs.Resource{
			Type:      s.typ,
			Namespace: r.NamespaceKey,
			Key:       r.Key,
		},
		Value: resourceValue(r),
	})

	return s.rstore.PutResource(ctx, s.fs, r)
}

func (s *store) UpdateResource(ctx context.Context, r *rpcenvironments.Resource) error {
	s.changes = append(s.changes, storagefs.Change{
		Verb: storagefs.VerbUpdate,
		Resource: storagefs.Resource{
			Type:      s.typ,
			Namespace: r.NamespaceKey,
			Key:       r.Key,
		},
		Value: resourceValue(r),
	})

	return s.rstore.PutResource(ctx, s.fs, r)
}

// resourceValue decodes the resource payload so templates can read the fields
// the change wrote. An undecodable payload is reported as absent rather than
// failing the write it describes.
func resourceValue(r *rpcenvironments.Resource) proto.Message {
	value, err := r.GetPayload().UnmarshalNew()
	if err != nil {
		return nil
	}

	return value
}

func (s *store) DeleteResource(ctx context.Context, namespace string, key string) error {
	s.changes = append(s.changes, storagefs.Change{
		Verb: storagefs.VerbDelete,
		Resource: storagefs.Resource{
			Type:      s.typ,
			Namespace: namespace,
			Key:       key,
		},
	})

	return s.rstore.DeleteResource(ctx, s.fs, namespace, key)
}

func (e *Environment) EvaluationStore() (storage.ReadOnlyStore, error) {
	return e.snap.Load(), nil
}

func (e *Environment) EvaluationNamespaceSnapshot(ctx context.Context, ns string) (*rpcevaluation.EvaluationNamespaceSnapshot, error) {
	return e.snap.Load().EvaluationNamespaceSnapshot(ctx, ns)
}

func (e *Environment) EvaluationNamespaceSnapshotSubscribe(ctx context.Context, ns string, ch chan<- *rpcevaluation.EvaluationNamespaceSnapshot) (io.Closer, error) {
	return e.publisher.Subscribe(ctx, ns, ch)
}

// Notify is called whenever the tracked branch is fetched and advances
func (e *Environment) Notify(ctx context.Context, refs map[string]string) error {
	e.mu.RLock()
	needsUpdate := false
	if hash, ok := refs[e.currentBranch]; ok && e.refs[e.currentBranch] != hash {
		needsUpdate = true
	}
	e.mu.RUnlock()

	if needsUpdate {
		if hash, ok := refs[e.currentBranch]; ok {
			e.mu.RLock()
			oldRef := e.refs[e.currentBranch]
			e.mu.RUnlock()

			e.logger.Debug(
				"updating base env snapshot",
				zap.String("environment", e.cfg.Name),
				zap.String("from", oldRef),
				zap.String("to", hash),
			)

			e.mu.Lock()
			e.refs[e.currentBranch] = hash
			e.mu.Unlock()

			if err := e.updateSnapshot(ctx); err != nil {
				return err
			}
		}
	}

	return nil
}

// RefreshResult contains the results of a RefreshEnvironment operation
type RefreshResult struct {
	NewBranches       []serverenvs.Environment
	DeletedBranchKeys []string
}

// RefreshEnvironment refreshes the environment from the remote repository
// and updates the local environment with the new branches and namespaces.
// It returns a RefreshResult containing newly observed environments to be added to the store
// and the keys of deleted branches to be removed from the store.
// Snapshot failures are collected and returned with whatever succeeded: a new branch is
// published only after its own snapshot builds, recorded refs advance only after a
// successful snapshot, and branches are pruned only after a complete enumeration.
func (e *Environment) RefreshEnvironment(ctx context.Context, refs map[string]string) (*RefreshResult, error) {
	result := &RefreshResult{
		NewBranches:       []serverenvs.Environment{},
		DeletedBranchKeys: []string{},
	}

	var refreshErrs []error

	// Check if base environment needs updating. Advance the recorded ref only
	// after the snapshot succeeds so a failed refresh stays eligible for retry
	// and the last good snapshot remains in place.
	e.mu.RLock()
	baseHash, baseOK := refs[e.currentBranch]
	baseRef := e.refs[e.currentBranch]
	e.mu.RUnlock()

	if baseOK && baseRef != baseHash {
		e.logger.Debug(
			"updating base env snapshot",
			zap.String("environment", e.cfg.Name),
			zap.String("from", baseRef),
			zap.String("to", baseHash),
		)

		if err := e.updateSnapshot(ctx); err != nil {
			refreshErrs = append(refreshErrs, fmt.Errorf("updating environment %q: %w", e.cfg.Name, err))
		} else {
			e.mu.Lock()
			e.refs[e.currentBranch] = baseHash
			e.mu.Unlock()
		}
	}

	iterator, err := e.listBranchEnvs(ctx)
	if err != nil {
		refreshErrs = append(refreshErrs, fmt.Errorf("listing branches: %w", err))
		return result, stderrors.Join(refreshErrs...)
	}

	// Track which branches still exist in Git. A branch is recorded as soon as
	// it is observed so a later snapshot failure cannot look like a deletion.
	existingBranches := make(map[string]struct{})

	for cfg := range iterator.All() {
		existingBranches[cfg.Name] = struct{}{}

		e.mu.RLock()
		env, ok := e.branches[cfg.Name]
		e.mu.RUnlock()

		// if we dont have an environment for this branch, create one
		if !ok {
			env, err = NewEnvironmentFromRepo(
				ctx,
				e.logger,
				cfg.EnvironmentConfig,
				e.repo,
				e.storage,
				evaluation.NoopPublisher, // TODO: we dont currently publish evaluation snapshots for branches
				e.serverTemplates,
			)
			if err != nil {
				refreshErrs = append(refreshErrs, fmt.Errorf("creating branch %q: %w", cfg.Name, err))
				continue
			}

			// Point at the branch before building so a failure cannot publish the
			// constructor's temporary snapshot of the base branch.
			env.currentBranch = cfg.branch
			env.base = e.Key()
			if err := env.updateSnapshot(ctx); err != nil {
				refreshErrs = append(refreshErrs, fmt.Errorf("updating branch %q: %w", cfg.Name, err))
				continue
			}

			// Copy the snapshotted hash before publishing env. After it is in the
			// branch map another refresh may update it.
			head := env.head
			e.mu.Lock()
			e.branches[cfg.Name] = env
			e.recordBranchRef(cfg.branch, refs, head)
			e.mu.Unlock()

			result.NewBranches = append(result.NewBranches, env)
			continue
		}

		// otherwise update the snapshot if the branch has advanced
		e.mu.RLock()
		oldRef := e.refs[cfg.branch]
		e.mu.RUnlock()

		hash, hashOK := refs[cfg.branch]
		if !hashOK || oldRef == hash {
			continue
		}

		e.logger.Debug(
			"updating branch env snapshot",
			zap.String("environment", cfg.Name),
			zap.String("from", oldRef),
			zap.String("to", hash),
		)

		if err := env.updateSnapshot(ctx); err != nil {
			// Leave the recorded ref and snapshot untouched so the next poll retries.
			refreshErrs = append(refreshErrs, fmt.Errorf("updating branch %q: %w", cfg.Name, err))
			continue
		}

		e.mu.Lock()
		e.refs[cfg.branch] = hash
		e.mu.Unlock()
	}

	if err := iterator.Err(); err != nil {
		// Keep additions from the refs that were observed. Pruning needs the
		// complete branch list, so an incomplete enumeration must not remove
		// anything still cached.
		refreshErrs = append(refreshErrs, fmt.Errorf("listing branches: %w", err))
		return result, stderrors.Join(refreshErrs...)
	}

	// Remove branches that no longer exist in Git
	e.mu.Lock()
	for branchName := range e.branches {
		if _, exists := existingBranches[branchName]; !exists {
			e.logger.Debug(
				"removing deleted branch from cache",
				zap.String("environment", e.cfg.Name),
				zap.String("branch", branchName),
			)
			delete(e.branches, branchName)
			delete(e.refs, e.branchRef(branchName))
			result.DeletedBranchKeys = append(result.DeletedBranchKeys, branchName)
		}
	}
	e.mu.Unlock()

	return result, stderrors.Join(refreshErrs...)
}

// recordBranchRef stores the ref that was successfully snapshotted.
// Caller must hold e.mu.
func (e *Environment) recordBranchRef(branch string, refs map[string]string, head plumbing.Hash) {
	if hash, ok := refs[branch]; ok {
		e.refs[branch] = hash
		return
	}
	if head != plumbing.ZeroHash {
		e.refs[branch] = head.String()
	}
}

func (e *Environment) updateSnapshot(ctx context.Context) error {
	hash, err := e.repo.Resolve(e.currentBranch)
	if err != nil {
		return err
	}

	e.mu.RLock()
	head := e.head
	e.mu.RUnlock()

	// check if head has advanced
	if head == hash {
		// head has not advanced so we skip building
		return nil
	}

	snap, err := e.buildSnapshot(ctx, hash)
	if err != nil {
		e.logger.Error("updating snapshot",
			zap.Error(err),
			zap.String("environment", e.cfg.Name))
		return err
	}

	// Store the snapshot and advance head *before* publishing it.
	//
	// Publish only notifies stream/SSE subscribers, which respond by refetching
	// through EvaluationNamespaceSnapshot, and that serves e.snap. Publishing
	// first would let a subscriber that refetches immediately read the previous
	// snapshot, or get "namespace not found" for a namespace that was just
	// created. The stream has already recorded the new digest as sent at that
	// point, so no further event follows and the client stays stale until the
	// next change. Storing first also means a publish failure can no longer
	// leave head un-advanced and the snapshot unswapped.
	e.mu.Lock()
	e.head = hash
	e.snap.Store(snap)
	reporter := e.readyReporter
	envKey := e.cfg.Name
	e.mu.Unlock()

	if err := e.publisher.Publish(snap); err != nil {
		// Publish is best-effort notification: the snapshot is already stored
		// and served via EvaluationNamespaceSnapshot. A slow or closed
		// subscriber must not fail the update.
		e.logger.Error("publishing snapshot",
			zap.Error(err),
			zap.String("environment", e.cfg.Name))
	}

	// Mark ready (sticky) and notify event-driven health aggregation.
	// Done after releasing the lock: the reporter only touches its own
	// state and the health server, never the environment.
	e.snapshotReady.Store(true)
	if reporter != nil {
		reporter.ReportSnapshotReady(envKey)
	}

	return nil
}

// buildSnapshot builds a snapshot from the current branch for all namespaces in the environment
func (e *Environment) buildSnapshot(ctx context.Context, hash plumbing.Hash) (snap *storagefs.Snapshot, err error) {
	return snap, e.repo.View(ctx, e.currentBranch, func(hash plumbing.Hash, fs environmentsfs.Filesystem) error {
		if e.cfg.Directory != "" {
			fs = environmentsfs.SubFilesystem(fs, e.cfg.Directory)
		}

		iofs := environmentsfs.ToFS(fs)
		conf, err := storagefs.GetConfig(e.logger, iofs, e.serverTemplates)
		if err != nil {
			return err
		}

		snap, err = storagefs.SnapshotFromFS(e.logger, conf, iofs)
		return err
	}, storagegit.ViewWithHash(hash))
}
