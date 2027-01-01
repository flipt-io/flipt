package git

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"text/template"
	"time"

	"github.com/go-git/go-git/v6"
	gitconfig "github.com/go-git/go-git/v6/config"
	"github.com/go-git/go-git/v6/plumbing"
	"github.com/go-git/go-git/v6/plumbing/object"
	"github.com/go-git/go-git/v6/plumbing/storer"
	gitstorage "github.com/go-git/go-git/v6/storage"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.flipt.io/flipt/errors"
	"go.flipt.io/flipt/internal/config"
	"go.flipt.io/flipt/internal/containers"
	"go.flipt.io/flipt/internal/server/environments"
	"go.flipt.io/flipt/internal/storage"
	"go.flipt.io/flipt/internal/storage/environments/evaluation"
	"go.flipt.io/flipt/internal/storage/environments/fs"
	storagefs "go.flipt.io/flipt/internal/storage/fs"
	storagegit "go.flipt.io/flipt/internal/storage/git"
	core "go.flipt.io/flipt/rpc/flipt/core"
	rpcenvironments "go.flipt.io/flipt/rpc/v2/environments"
	rpcevaluation "go.flipt.io/flipt/rpc/v2/evaluation"
	"go.uber.org/zap/zaptest"
	"google.golang.org/protobuf/types/known/anypb"
)

func Test_Environment_messageForChanges(t *testing.T) {
	for _, test := range []struct {
		name            string
		changes         []storagefs.Change
		tmpl            *template.Template
		expectedMessage string
		expectedErr     error
	}{
		{
			name:        "no changes",
			expectedErr: git.ErrEmptyCommit,
		},
		{
			name: "single change",
			changes: []storagefs.Change{
				{
					Verb: storagefs.VerbCreate,
					Resource: storagefs.Resource{
						Type: environments.NewResourceType("flipt.config", "Namespace"),
						Key:  "default",
					},
				},
			},
			expectedMessage: `create namespace default`,
		},
		{
			name: "multiple changes",
			changes: []storagefs.Change{
				{
					Verb: storagefs.VerbCreate,
					Resource: storagefs.Resource{
						Type:      environments.NewResourceType("flipt.core", "Flag"),
						Namespace: "default",
						Key:       "someFeature",
					},
				},
				{
					Verb: storagefs.VerbDelete,
					Resource: storagefs.Resource{
						Type:      environments.NewResourceType("flipt.core", "Segment"),
						Namespace: "default",
						Key:       "someSegment",
					},
				},
			},
			expectedMessage: `updated multiple resources

create flag default/someFeature
delete segment default/someSegment`,
		},
		{
			name: "single change",
			changes: []storagefs.Change{
				{
					Verb: storagefs.VerbUpdate,
					Resource: storagefs.Resource{
						Type:      environments.NewResourceType("flipt.core", "Flag"),
						Namespace: "default",
						Key:       "some-flag",
					},
				},
			},
			tmpl: template.Must(template.New("commitMessage").Parse(`{{- if eq (len .Changes) 1 }}
        {{- printf "feat(flipt/%s): %s" .Environment.Name (index .Changes 0) }}
        {{- else -}}
        updated multiple resources
        {{ range $change := .Changes }}
        {{- printf "feat(flipt/%s): %s" .Environment.Name $change }}
        {{- end }}
        {{- end }}`)),
			expectedMessage: `feat(flipt/production): update flag default/some-flag`,
		},
		{
			name: "change value is available to the template",
			changes: []storagefs.Change{
				{
					Verb: storagefs.VerbUpdate,
					Resource: storagefs.Resource{
						Type:      environments.NewResourceType("flipt.core", "Flag"),
						Namespace: "production",
						Key:       "my-flag",
					},
					Value: &core.Flag{Key: "my-flag", Enabled: true},
				},
			},
			tmpl: template.Must(template.New("commitMessage").Parse(
				`{{- with index .Changes 0 }}{{ .Verb }} {{ .Resource }} (enabled: {{ .Value.Enabled }}){{ end }}`)),
			expectedMessage: `update flag production/my-flag (enabled: true)`,
		},
		{
			name: "change without a value still renders",
			changes: []storagefs.Change{
				{
					Verb: storagefs.VerbDelete,
					Resource: storagefs.Resource{
						Type:      environments.NewResourceType("flipt.core", "Segment"),
						Namespace: "production",
						Key:       "some-segment",
					},
				},
			},
			tmpl: template.Must(template.New("commitMessage").Parse(
				`{{- with index .Changes 0 }}{{ .Verb }} {{ .Resource }} (value: {{ .Value }}){{ end }}`)),
			expectedMessage: `delete segment production/some-segment (value: <nil>)`,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			env := &Environment{
				cfg: &config.EnvironmentConfig{
					Name: "production",
				},
			}

			template := test.tmpl
			if template == nil {
				template = storagefs.DefaultFliptConfig(config.TemplatesConfig{}).Templates.CommitMessageTemplate
			}

			msg, err := env.messageForChanges(template, test.changes...)
			if test.expectedErr != nil {
				require.ErrorIs(t, err, test.expectedErr)
				return
			}

			require.NoError(t, err)
			assert.Equal(t, test.expectedMessage, msg)
		})
	}
}

//nolint:unparam
func newTestEnvironment(t *testing.T, envName string) *Environment {
	logger := zaptest.NewLogger(t)
	ctx := t.Context()
	repo, err := storagegit.NewRepository(ctx, logger)
	require.NoError(t, err)
	storage := fs.NewStorage(logger)
	cfg := &config.EnvironmentConfig{Name: envName}
	env, err := NewEnvironmentFromRepo(ctx, logger, cfg, repo, storage, evaluation.NoopPublisher, config.TemplatesConfig{})
	require.NoError(t, err)
	return env
}

func Test_Environment_BranchCreation(t *testing.T) {
	env := newTestEnvironment(t, "production")
	ctx := t.Context()

	branchEnv, err := env.Branch(ctx, "flipt/production/testbranch")
	require.NoError(t, err)
	assert.NotNil(t, branchEnv)
	assert.NotEqual(t, env.Key(), branchEnv.Key())
	assert.Contains(t, branchEnv.(*Environment).currentBranch, "flipt/production/")
}

func Test_Environment_ListBranches(t *testing.T) {
	env := newTestEnvironment(t, "production")
	ctx := t.Context()

	// No branches yet
	resp, err := env.ListBranches(ctx)
	require.NoError(t, err)
	assert.Empty(t, resp.Branches)

	// Create a branch
	_, err = env.Branch(ctx, "flipt/production/testbranch")
	require.NoError(t, err)

	resp, err = env.ListBranches(ctx)
	require.NoError(t, err)
	assert.Len(t, resp.Branches, 1)
	assert.Contains(t, resp.Branches[0].Ref, "flipt/production/")
}

func Test_Environment_ProposeNotImplemented(t *testing.T) {
	env := newTestEnvironment(t, "production")
	ctx := t.Context()

	_, err := env.Propose(ctx, nil, environments.ProposalOptions{})
	require.Error(t, err)
	assert.ErrorIs(t, err, errors.ErrNotImplemented("Propose not implemented in non-commercial version"))
}

func Test_Environment_ListBranchedChangesNotImplemented(t *testing.T) {
	env := newTestEnvironment(t, "production")
	ctx := t.Context()

	_, err := env.ListBranchedChanges(ctx, nil)
	require.Error(t, err)
	assert.ErrorIs(t, err, errors.ErrNotImplemented("ListBranchedChanges not implemented in non-commercial version"))
}

func Test_Environment_RefreshEnvironment(t *testing.T) {
	env := newTestEnvironment(t, "production")
	ctx := t.Context()

	// Simulate creating a branch directly in the repo
	branchName := "flipt/production/testbranch"
	err := env.repo.CreateBranchIfNotExists(ctx, branchName, storagegit.WithBase(env.currentBranch))
	require.NoError(t, err)

	// Simulate refs map as would be passed by the repository
	references, err := env.repo.References()
	require.NoError(t, err)
	refs := map[string]string{}
	_ = references.ForEach(func(r *plumbing.Reference) error {
		if r.Name().IsRemote() {
			refs[strings.TrimPrefix(r.Name().String(), "refs/remotes/origin/")] = r.Hash().String()
		}
		return nil
	})

	result, err := env.RefreshEnvironment(ctx, refs)
	require.NoError(t, err)
	assert.NotEmpty(t, result.NewBranches)
	assert.Empty(t, result.DeletedBranchKeys)
	found := false
	for _, b := range result.NewBranches {
		if b.Key() == "testbranch" {
			found = true
		}
	}
	assert.True(t, found, "expected to find new branch environment 'testbranch'")
}

func Test_Environment_RefreshEnvironment_DeletedBranches(t *testing.T) {
	env := newTestEnvironment(t, "production")
	ctx := t.Context()

	// Create a branch in the repo
	branchName := "flipt/production/testbranch"
	err := env.repo.CreateBranchIfNotExists(ctx, branchName, storagegit.WithBase(env.currentBranch))
	require.NoError(t, err)

	// First refresh to add the branch to environment
	references, err := env.repo.References()
	require.NoError(t, err)
	refs := map[string]string{}
	_ = references.ForEach(func(r *plumbing.Reference) error {
		if r.Name().IsRemote() {
			refs[strings.TrimPrefix(r.Name().String(), "refs/remotes/origin/")] = r.Hash().String()
		}
		return nil
	})

	result, err := env.RefreshEnvironment(ctx, refs)
	require.NoError(t, err)
	assert.Len(t, result.NewBranches, 1)
	assert.Empty(t, result.DeletedBranchKeys)
	assert.Equal(t, "testbranch", result.NewBranches[0].Key())

	// Verify the branch is in the environment's branches map
	assert.Contains(t, env.branches, "testbranch")

	// Delete the branch from Git (both local and remote tracking ref)
	err = env.repo.DeleteBranch(ctx, branchName)
	require.NoError(t, err)

	// Also need to remove the remote tracking reference since we're using in-memory storage
	remoteRef := plumbing.NewRemoteReferenceName("origin", branchName)
	_ = env.repo.Storer.RemoveReference(remoteRef)

	// Refresh references after deletion
	references, err = env.repo.References()
	require.NoError(t, err)
	refs = map[string]string{}
	_ = references.ForEach(func(r *plumbing.Reference) error {
		if r.Name().IsRemote() {
			refs[strings.TrimPrefix(r.Name().String(), "refs/remotes/origin/")] = r.Hash().String()
		}
		return nil
	})

	// Verify the branch is not in refs anymore
	assert.NotContains(t, refs, branchName, "deleted branch should not be in refs")

	// Second refresh should detect the deleted branch
	result, err = env.RefreshEnvironment(ctx, refs)
	require.NoError(t, err)
	assert.Empty(t, result.NewBranches, "should not find any new branches")
	assert.Len(t, result.DeletedBranchKeys, 1, "should find one deleted branch")
	assert.Equal(t, "testbranch", result.DeletedBranchKeys[0])

	// Verify the branch is removed from the environment's branches map
	assert.NotContains(t, env.branches, "testbranch")
}

const featuresPath = "default/features.yaml"

const invalidFeatureYAML = "version: \"1.6\"\nflags: \"not-a-list\"\n"

func booleanFlagYAML(key, name string) string {
	return fmt.Sprintf(`version: "1.6"
namespace:
  key: default
  name: Default
flags:
  - key: %s
    name: %s
    type: BOOLEAN_FLAG_TYPE
    enabled: true
    variants: []
    rules: []
    rollouts: []
segments: []
`, key, name)
}

func remoteRefs(t *testing.T, repo *storagegit.Repository) map[string]string {
	t.Helper()

	references, err := repo.References()
	require.NoError(t, err)

	refs := map[string]string{}
	require.NoError(t, references.ForEach(func(r *plumbing.Reference) error {
		if r.Name().IsRemote() {
			refs[strings.TrimPrefix(r.Name().String(), "refs/remotes/origin/")] = r.Hash().String()
		}
		return nil
	}))

	return refs
}

func commitBranchFile(t *testing.T, repo *storagegit.Repository, branch, contents, message string) plumbing.Hash {
	t.Helper()

	hash, err := repo.UpdateAndPush(t.Context(), branch, func(filesystem fs.Filesystem) (string, error) {
		fi, err := filesystem.OpenFile(featuresPath, os.O_CREATE|os.O_RDWR|os.O_TRUNC, 0o644)
		if err != nil {
			return "", err
		}
		if _, err := fi.Write([]byte(contents)); err != nil {
			_ = fi.Close()
			return "", err
		}
		return message, fi.Close()
	})
	require.NoError(t, err)

	return hash
}

func branchKeys(envs []environments.Environment) []string {
	keys := make([]string, 0, len(envs))
	for _, env := range envs {
		keys = append(keys, env.Key())
	}
	return keys
}

func requireFlagName(t *testing.T, env environments.Environment, key, name string) {
	t.Helper()

	eval, err := env.EvaluationStore()
	require.NoError(t, err)

	flag, err := eval.GetFlag(t.Context(), storage.NewResource("default", key))
	require.NoError(t, err)
	assert.Equal(t, name, flag.Name)
}

func Test_Environment_RefreshEnvironment_InvalidBranchRetriesUntilValid(t *testing.T) {
	env := newTestEnvironment(t, "production")
	ctx := t.Context()

	const branch = "flipt/production/broken"
	require.NoError(t, env.repo.CreateBranchIfNotExists(ctx, branch, storagegit.WithBase(env.currentBranch)))
	commitBranchFile(t, env.repo, branch, invalidFeatureYAML, "invalid features")

	for range 4 {
		result, err := env.RefreshEnvironment(ctx, remoteRefs(t, env.repo))
		require.Error(t, err)
		require.ErrorContains(t, err, `"broken"`)
		assert.NotContains(t, branchKeys(result.NewBranches), "broken")
		assert.NotContains(t, env.branches, "broken")
		_, recorded := env.refs[branch]
		assert.False(t, recorded, "failed snapshot must not record a successful ref")
	}

	commitBranchFile(t, env.repo, branch, booleanFlagYAML("branch_flag", "Branch Flag"), "valid features")

	result, err := env.RefreshEnvironment(ctx, remoteRefs(t, env.repo))
	require.NoError(t, err)
	assert.Equal(t, []string{"broken"}, branchKeys(result.NewBranches))
	require.Contains(t, env.branches, "broken")
	requireFlagName(t, result.NewBranches[0], "branch_flag", "Branch Flag")
	assert.Equal(t, remoteRefs(t, env.repo)[branch], env.refs[branch])
	assert.Equal(t, "production", result.NewBranches[0].(*Environment).base)

	result, err = env.RefreshEnvironment(ctx, remoteRefs(t, env.repo))
	require.NoError(t, err)
	assert.Empty(t, result.NewBranches, "unchanged branch must not be delivered again")
	assert.Empty(t, result.DeletedBranchKeys)
	requireFlagName(t, env.branches["broken"], "branch_flag", "Branch Flag")
}

func Test_Environment_RefreshEnvironment_PartialSuccess(t *testing.T) {
	env := newTestEnvironment(t, "production")
	ctx := t.Context()

	const (
		existingBranch = "flipt/production/existing"
		doomedBranch   = "flipt/production/doomed"
		badBranch      = "flipt/production/bad"
		goodBranch     = "flipt/production/good"
	)

	require.NoError(t, env.repo.CreateBranchIfNotExists(ctx, existingBranch, storagegit.WithBase(env.currentBranch)))
	commitBranchFile(t, env.repo, existingBranch, booleanFlagYAML("existing_flag", "Existing One"), "existing v1")
	require.NoError(t, env.repo.CreateBranchIfNotExists(ctx, doomedBranch, storagegit.WithBase(env.currentBranch)))
	commitBranchFile(t, env.repo, doomedBranch, booleanFlagYAML("doomed_flag", "Doomed Flag"), "doomed features")

	result, err := env.RefreshEnvironment(ctx, remoteRefs(t, env.repo))
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"existing", "doomed"}, branchKeys(result.NewBranches))

	var existing environments.Environment
	for _, branchEnv := range result.NewBranches {
		if branchEnv.Key() == "existing" {
			existing = branchEnv
		}
	}
	require.NotNil(t, existing)
	requireFlagName(t, existing, "existing_flag", "Existing One")

	require.NoError(t, env.repo.DeleteBranch(ctx, doomedBranch))
	require.NoError(t, env.repo.Storer.RemoveReference(plumbing.NewRemoteReferenceName("origin", doomedBranch)))

	require.NoError(t, env.repo.CreateBranchIfNotExists(ctx, badBranch, storagegit.WithBase(env.currentBranch)))
	commitBranchFile(t, env.repo, badBranch, invalidFeatureYAML, "invalid features")
	require.NoError(t, env.repo.CreateBranchIfNotExists(ctx, goodBranch, storagegit.WithBase(env.currentBranch)))
	commitBranchFile(t, env.repo, goodBranch, booleanFlagYAML("good_flag", "Good Flag"), "good features")
	commitBranchFile(t, env.repo, existingBranch, booleanFlagYAML("existing_flag", "Existing Two"), "existing v2")

	result, err = env.RefreshEnvironment(ctx, remoteRefs(t, env.repo))
	require.Error(t, err)
	require.ErrorContains(t, err, `"bad"`)
	assert.ElementsMatch(t, []string{"good"}, branchKeys(result.NewBranches))
	assert.ElementsMatch(t, []string{"doomed"}, result.DeletedBranchKeys)
	assert.NotContains(t, env.branches, "bad")
	assert.NotContains(t, env.branches, "doomed")
	_, recorded := env.refs[badBranch]
	assert.False(t, recorded)
	assert.Contains(t, env.branches, "good")
	assert.Contains(t, env.branches, "existing")
	assert.Same(t, existing, env.branches["existing"])
	requireFlagName(t, existing, "existing_flag", "Existing Two")
	assert.Equal(t, remoteRefs(t, env.repo)[existingBranch], env.refs[existingBranch])
	requireFlagName(t, env.branches["good"], "good_flag", "Good Flag")

	baseEval, err := env.EvaluationStore()
	require.NoError(t, err)
	_, err = baseEval.GetFlag(ctx, storage.NewResource("default", "good_flag"))
	require.Error(t, err, "branch snapshot must not replace the base environment")
}

func Test_Environment_RefreshEnvironment_ExistingBranchKeepsLastSnapshot(t *testing.T) {
	env := newTestEnvironment(t, "production")
	ctx := t.Context()

	const branch = "flipt/production/feature"
	require.NoError(t, env.repo.CreateBranchIfNotExists(ctx, branch, storagegit.WithBase(env.currentBranch)))
	commitBranchFile(t, env.repo, branch, booleanFlagYAML("feature_flag", "Version One"), "feature v1")

	result, err := env.RefreshEnvironment(ctx, remoteRefs(t, env.repo))
	require.NoError(t, err)
	require.Equal(t, []string{"feature"}, branchKeys(result.NewBranches))
	feature := result.NewBranches[0]
	requireFlagName(t, feature, "feature_flag", "Version One")
	goodRef := env.refs[branch]
	require.NotEmpty(t, goodRef)

	commitBranchFile(t, env.repo, branch, invalidFeatureYAML, "break feature")
	badRefs := remoteRefs(t, env.repo)
	require.NotEqual(t, goodRef, badRefs[branch])

	for range 3 {
		result, err = env.RefreshEnvironment(ctx, badRefs)
		require.Error(t, err)
		require.ErrorContains(t, err, `"feature"`)
		assert.Empty(t, result.NewBranches)
		assert.Equal(t, goodRef, env.refs[branch])
		assert.Same(t, feature, env.branches["feature"])
		requireFlagName(t, feature, "feature_flag", "Version One")
	}

	commitBranchFile(t, env.repo, branch, booleanFlagYAML("feature_flag", "Version Two"), "feature v2")

	result, err = env.RefreshEnvironment(ctx, remoteRefs(t, env.repo))
	require.NoError(t, err)
	assert.Empty(t, result.NewBranches)
	assert.Same(t, feature, env.branches["feature"])
	assert.NotEqual(t, goodRef, env.refs[branch])
	assert.Equal(t, remoteRefs(t, env.repo)[branch], env.refs[branch])
	requireFlagName(t, feature, "feature_flag", "Version Two")
}

func Test_Environment_RefreshEnvironment_BaseFailurePreservesRef(t *testing.T) {
	env := newTestEnvironment(t, "production")
	ctx := t.Context()

	commitBranchFile(t, env.repo, env.currentBranch, booleanFlagYAML("base_flag", "Base One"), "base v1")

	result, err := env.RefreshEnvironment(ctx, remoteRefs(t, env.repo))
	require.NoError(t, err)
	assert.Empty(t, result.NewBranches)
	goodRef := env.refs[env.currentBranch]
	require.NotEmpty(t, goodRef)
	requireFlagName(t, env, "base_flag", "Base One")

	const branch = "flipt/production/unrelated"
	require.NoError(t, env.repo.CreateBranchIfNotExists(ctx, branch, storagegit.WithBase(env.currentBranch)))
	commitBranchFile(t, env.repo, branch, booleanFlagYAML("other_flag", "Other Flag"), "unrelated features")
	commitBranchFile(t, env.repo, env.currentBranch, invalidFeatureYAML, "break base")

	badRefs := remoteRefs(t, env.repo)
	result, err = env.RefreshEnvironment(ctx, badRefs)
	require.Error(t, err)
	require.ErrorContains(t, err, `"production"`)
	assert.Equal(t, goodRef, env.refs[env.currentBranch])
	requireFlagName(t, env, "base_flag", "Base One")
	assert.ElementsMatch(t, []string{"unrelated"}, branchKeys(result.NewBranches))
	requireFlagName(t, result.NewBranches[0], "other_flag", "Other Flag")

	result, err = env.RefreshEnvironment(ctx, badRefs)
	require.Error(t, err)
	assert.Empty(t, result.NewBranches, "unrelated branch must not be delivered again")
	assert.Equal(t, goodRef, env.refs[env.currentBranch])
	requireFlagName(t, env, "base_flag", "Base One")

	commitBranchFile(t, env.repo, env.currentBranch, booleanFlagYAML("base_flag", "Base Two"), "repair base")

	result, err = env.RefreshEnvironment(ctx, remoteRefs(t, env.repo))
	require.NoError(t, err)
	assert.Empty(t, result.NewBranches)
	assert.NotEqual(t, goodRef, env.refs[env.currentBranch])
	assert.Equal(t, remoteRefs(t, env.repo)[env.currentBranch], env.refs[env.currentBranch])
	requireFlagName(t, env, "base_flag", "Base Two")
}

func Test_Environment_RefreshEnvironment_JoinsBranchErrors(t *testing.T) {
	env := newTestEnvironment(t, "production")
	ctx := t.Context()

	for _, name := range []string{"bad-a", "bad-b"} {
		branch := "flipt/production/" + name
		require.NoError(t, env.repo.CreateBranchIfNotExists(ctx, branch, storagegit.WithBase(env.currentBranch)))
		commitBranchFile(t, env.repo, branch, invalidFeatureYAML, "invalid features")
	}

	result, err := env.RefreshEnvironment(ctx, remoteRefs(t, env.repo))
	require.Error(t, err)
	require.ErrorContains(t, err, `"bad-a"`)
	require.ErrorContains(t, err, `"bad-b"`)
	assert.Empty(t, result.NewBranches)
	assert.Empty(t, result.DeletedBranchKeys)
	assert.NotContains(t, env.branches, "bad-a")
	assert.NotContains(t, env.branches, "bad-b")
}

// errAtEndStorer yields every reference and then fails, so a refresh observes a
// partial branch list without a production injection seam.
type errAtEndStorer struct {
	gitstorage.Storer
	err error
}

type errAtEndIter struct {
	storer.ReferenceIter
	err error
}

func (s errAtEndStorer) IterReferences() (storer.ReferenceIter, error) {
	iter, err := s.Storer.IterReferences()
	if err != nil {
		return nil, err
	}
	return errAtEndIter{ReferenceIter: iter, err: s.err}, nil
}

func (i errAtEndIter) Next() (*plumbing.Reference, error) {
	ref, err := i.ReferenceIter.Next()
	if errors.Is(err, io.EOF) {
		return nil, i.err
	}
	return ref, err
}

// ForEach must be implemented on the wrapper. The embedded iterator's ForEach
// calls its own Next and would never observe the error returned above.
func (i errAtEndIter) ForEach(cb func(*plumbing.Reference) error) error {
	defer i.Close()

	for {
		ref, err := i.Next()
		if err != nil {
			return err
		}
		if err := cb(ref); err != nil {
			if errors.Is(err, storer.ErrStop) {
				return nil
			}
			return err
		}
	}
}

// errIterStorer fails reference enumeration before any ref is yielded.
type errIterStorer struct {
	gitstorage.Storer
	err error
}

func (s errIterStorer) IterReferences() (storer.ReferenceIter, error) {
	return nil, s.err
}

func Test_Environment_RefreshEnvironment_ListErrorSkipsPrune(t *testing.T) {
	env := newTestEnvironment(t, "production")

	env.branches["stale"] = &Environment{cfg: &config.EnvironmentConfig{Name: "stale"}}
	env.refs[env.branchRef("stale")] = "stale-ref"

	listErr := errors.New("references unavailable")
	env.repo.Storer = errIterStorer{Storer: env.repo.Storer, err: listErr}
	t.Cleanup(func() {
		if wrapped, ok := env.repo.Storer.(errIterStorer); ok {
			env.repo.Storer = wrapped.Storer
		}
	})

	result, err := env.RefreshEnvironment(t.Context(), map[string]string{})
	require.ErrorIs(t, err, listErr)
	require.NotNil(t, result)
	assert.Empty(t, result.NewBranches)
	assert.Empty(t, result.DeletedBranchKeys)
	assert.Contains(t, env.branches, "stale")
	assert.Equal(t, "stale-ref", env.refs[env.branchRef("stale")])
}

func Test_Environment_RefreshEnvironment_IteratorErrorSkipsPrune(t *testing.T) {
	env := newTestEnvironment(t, "production")
	ctx := t.Context()

	env.branches["stale"] = &Environment{cfg: &config.EnvironmentConfig{Name: "stale"}}
	env.refs[env.branchRef("stale")] = "stale-ref"

	const branch = "flipt/production/kept"
	require.NoError(t, env.repo.CreateBranchIfNotExists(ctx, branch, storagegit.WithBase(env.currentBranch)))
	commitBranchFile(t, env.repo, branch, booleanFlagYAML("kept_flag", "Kept Flag"), "kept features")

	refs := remoteRefs(t, env.repo)
	env.refs[env.currentBranch] = refs[env.currentBranch]

	enumErr := errors.New("incomplete branch enumeration")
	env.repo.Storer = errAtEndStorer{Storer: env.repo.Storer, err: enumErr}
	t.Cleanup(func() {
		if wrapped, ok := env.repo.Storer.(errAtEndStorer); ok {
			env.repo.Storer = wrapped.Storer
		}
	})

	result, err := env.RefreshEnvironment(ctx, refs)
	require.ErrorIs(t, err, enumErr)
	assert.ElementsMatch(t, []string{"kept"}, branchKeys(result.NewBranches))
	assert.Empty(t, result.DeletedBranchKeys)
	assert.Contains(t, env.branches, "kept")
	assert.Contains(t, env.branches, "stale")
	assert.Equal(t, "stale-ref", env.refs[env.branchRef("stale")])
	requireFlagName(t, env.branches["kept"], "kept_flag", "Kept Flag")

	env.repo.Storer = env.repo.Storer.(errAtEndStorer).Storer

	result, err = env.RefreshEnvironment(ctx, remoteRefs(t, env.repo))
	require.NoError(t, err)
	assert.Empty(t, result.NewBranches)
	assert.ElementsMatch(t, []string{"stale"}, result.DeletedBranchKeys)
	assert.NotContains(t, env.branches, "stale")
	assert.Contains(t, env.branches, "kept")
	_, recorded := env.refs[env.branchRef("stale")]
	assert.False(t, recorded)
}

func Test_Environment_GetAndListNamespaces(t *testing.T) {
	env := newTestEnvironment(t, "production")
	ctx := t.Context()

	// Initially, only the default namespace should exist
	resp, err := env.ListNamespaces(ctx)
	require.NoError(t, err)
	assert.Len(t, resp.Items, 1)
	assert.Equal(t, "default", resp.Items[0].Key)

	// GetNamespace for default
	nsResp, err := env.GetNamespace(ctx, "default")
	require.NoError(t, err)
	assert.Equal(t, "default", nsResp.Namespace.Key)
}

func Test_Environment_CreateUpdateDeleteNamespace(t *testing.T) {
	env := newTestEnvironment(t, "production")
	ctx := t.Context()

	// Get current revision
	rev := ""
	resp, err := env.ListNamespaces(ctx)
	require.NoError(t, err)
	if resp != nil {
		rev = resp.Revision
	}

	// Create a new namespace
	ns := &rpcenvironments.Namespace{
		Key:         "team-a",
		Name:        "Team A",
		Description: new("Team A namespace"),
	}
	newRev, err := env.CreateNamespace(ctx, rev, ns)
	require.NoError(t, err)
	assert.NotEmpty(t, newRev)

	// ListNamespaces should now include the new namespace
	resp, err = env.ListNamespaces(ctx)
	require.NoError(t, err)
	found := false
	for _, n := range resp.Items {
		if n.Key == "team-a" {
			found = true
			assert.Equal(t, "Team A", n.Name)
			assert.Equal(t, "Team A namespace", n.GetDescription())
		}
	}
	assert.True(t, found)

	// Update the namespace
	ns.Name = "Team A Updated"
	ns.Description = new("Updated desc")
	updatedRev, err := env.UpdateNamespace(ctx, resp.Revision, ns)
	require.NoError(t, err)
	assert.NotEmpty(t, updatedRev)

	// GetNamespace should reflect the update
	nsResp, err := env.GetNamespace(ctx, "team-a")
	require.NoError(t, err)
	assert.Equal(t, "Team A Updated", nsResp.Namespace.Name)
	assert.Equal(t, "Updated desc", nsResp.Namespace.GetDescription())

	// Delete the namespace
	finalRev, err := env.DeleteNamespace(ctx, nsResp.Revision, "team-a")
	require.NoError(t, err)
	assert.NotEmpty(t, finalRev)

	// ListNamespaces should not include the deleted namespace
	resp, err = env.ListNamespaces(ctx)
	require.NoError(t, err)
	for _, n := range resp.Items {
		assert.NotEqual(t, "team-a", n.Key)
	}
}

// Minimal ResourceType and ResourceStorage for View/Update tests

type testResourceStorage struct {
	getCalled, listCalled, putCalled, deleteCalled bool
}

func (t *testResourceStorage) ResourceType() environments.ResourceType {
	return environments.NewResourceType("test", "Test")
}

func (t *testResourceStorage) GetResource(_ context.Context, _ fs.Filesystem, ns, key string) (*rpcenvironments.Resource, error) {
	t.getCalled = true
	return &rpcenvironments.Resource{NamespaceKey: ns, Key: key}, nil
}

func (t *testResourceStorage) ListResources(_ context.Context, _ fs.Filesystem, ns string) ([]*rpcenvironments.Resource, error) {
	t.listCalled = true
	return []*rpcenvironments.Resource{{NamespaceKey: ns, Key: "foo"}}, nil
}

func (t *testResourceStorage) PutResource(_ context.Context, _ fs.Filesystem, r *rpcenvironments.Resource) error {
	t.putCalled = true
	return nil
}

func (t *testResourceStorage) DeleteResource(_ context.Context, _ fs.Filesystem, ns, key string) error {
	t.deleteCalled = true
	return nil
}

func Test_Environment_ViewAndUpdate(t *testing.T) {
	logger := zaptest.NewLogger(t)
	ctx := t.Context()
	repo, err := storagegit.NewRepository(ctx, logger)
	require.NoError(t, err)
	storage := fs.NewStorage(logger)
	cfg := &config.EnvironmentConfig{Name: "production"}
	env, err := NewEnvironmentFromRepo(ctx, logger, cfg, repo, storage, evaluation.NoopPublisher, config.TemplatesConfig{})
	require.NoError(t, err)

	// Inject test resource storage
	rs := &testResourceStorage{}
	env.storage = fs.NewStorage(logger, rs)

	// View
	err = env.View(ctx, rs.ResourceType(), func(_ context.Context, s environments.ResourceStoreView) error {
		resp, err := s.GetResource(ctx, "default", "foo")
		require.NoError(t, err)
		assert.Equal(t, "foo", resp.Resource.Key)
		return nil
	})
	require.NoError(t, err)
	assert.True(t, rs.getCalled)

	// Update
	resp, err := env.ListNamespaces(ctx)
	require.NoError(t, err)
	rev := resp.Revision

	_, err = env.Update(ctx, rev, rs.ResourceType(), func(_ context.Context, s environments.ResourceStore) error {
		err := s.CreateResource(ctx, &rpcenvironments.Resource{NamespaceKey: "default", Key: "bar"})
		require.NoError(t, err)
		return nil
	})
	require.NoError(t, err)
	assert.True(t, rs.putCalled)
}

func Test_store_UpdateResource_and_DeleteResource(t *testing.T) {
	ctx := t.Context()
	rs := &testResourceStorage{}
	st := &store{
		typ:    rs.ResourceType(),
		rstore: rs,
		fs:     nil, // not used in mock
	}

	// Test UpdateResource
	resource := &rpcenvironments.Resource{NamespaceKey: "default", Key: "bar"}
	err := st.UpdateResource(ctx, resource)
	require.NoError(t, err)
	assert.True(t, rs.putCalled)
	assert.Len(t, st.changes, 1)
	assert.Equal(t, storagefs.VerbUpdate, st.changes[0].Verb)
	assert.Equal(t, "bar", st.changes[0].Resource.Key)
	assert.Nil(t, st.changes[0].Value, "a resource without a payload has no decoded value")

	// Test DeleteResource
	rs.putCalled = false // reset
	rs.deleteCalled = false
	st.changes = nil
	err = st.DeleteResource(ctx, "default", "baz")
	require.NoError(t, err)
	assert.True(t, rs.deleteCalled)
	assert.Len(t, st.changes, 1)
	assert.Equal(t, storagefs.VerbDelete, st.changes[0].Verb)
	assert.Equal(t, "baz", st.changes[0].Resource.Key)
	assert.Nil(t, st.changes[0].Value)
}

func Test_store_UpdateResource_records_the_decoded_payload(t *testing.T) {
	ctx := t.Context()
	rs := &testResourceStorage{}
	st := &store{
		typ:    rs.ResourceType(),
		rstore: rs,
		fs:     nil, // not used in mock
	}

	payload, err := anypb.New(&core.Flag{Key: "my-flag", Enabled: true})
	require.NoError(t, err)

	err = st.UpdateResource(ctx, &rpcenvironments.Resource{
		NamespaceKey: "default",
		Key:          "my-flag",
		Payload:      payload,
	})
	require.NoError(t, err)
	require.Len(t, st.changes, 1)

	flag, ok := st.changes[0].Value.(*core.Flag)
	require.True(t, ok, "the change value is the decoded payload")
	assert.True(t, flag.Enabled)

	t.Run("an undecodable payload is dropped instead of failing the write", func(t *testing.T) {
		rs.putCalled = false
		st.changes = nil

		err := st.UpdateResource(ctx, &rpcenvironments.Resource{
			NamespaceKey: "default",
			Key:          "broken",
			Payload:      &anypb.Any{TypeUrl: "type.googleapis.com/flipt.core.Flag", Value: []byte("not protobuf")},
		})
		require.NoError(t, err, "the resource write must still succeed")
		assert.True(t, rs.putCalled)
		require.Len(t, st.changes, 1)
		assert.Nil(t, st.changes[0].Value)
	})
}

func Test_store_ListResources(t *testing.T) {
	ctx := t.Context()
	rs := &testResourceStorage{}
	st := &store{
		typ:    rs.ResourceType(),
		rstore: rs,
		fs:     nil, // not used in mock
		base:   plumbing.NewHash("deadbeef"),
	}

	resp, err := st.ListResources(ctx, "default")
	require.NoError(t, err)
	assert.NotNil(t, resp)
	assert.Len(t, resp.Resources, 1)
	assert.Equal(t, "foo", resp.Resources[0].Key)
	assert.Equal(t, "deadbeef00000000000000000000000000000000", resp.Revision)
	assert.True(t, rs.listCalled)
}

func Test_NewEnvironmentFromRepo_InitialSnapshot(t *testing.T) {
	ctx := t.Context()
	logger := zaptest.NewLogger(t)

	// Create a test repository
	repo, err := storagegit.NewRepository(ctx, logger)
	require.NoError(t, err)

	// Create environment configuration
	cfg := &config.EnvironmentConfig{
		Name:    "test",
		Storage: "local",
	}

	// Create environment storage
	storage := fs.NewStorage(logger)

	// Create publisher
	publisher := evaluation.NoopPublisher

	// Create environment from repository
	env, err := NewEnvironmentFromRepo(ctx, logger, cfg, repo, storage, publisher, config.TemplatesConfig{})
	require.NoError(t, err)

	// Verify that the snapshot was built (not nil) - this is the key issue
	// Even for an empty repository, the snapshot should be initialized
	evaluationStore, err := env.EvaluationStore()
	require.NoError(t, err)
	require.NotNil(t, evaluationStore)

	// The snapshot should be accessible even if empty
	// This verifies the fix - that updateSnapshot() was called during initialization
	snapshot, ok := evaluationStore.(*storagefs.Snapshot)
	require.True(t, ok, "EvaluationStore should return a Snapshot")
	require.NotNil(t, snapshot)
}

func Test_Environment_Branches(t *testing.T) {
	env := newTestEnvironment(t, "production")

	branches := env.Branches()
	assert.Len(t, branches, 2)
	assert.Contains(t, branches, env.currentBranch)
	assert.Contains(t, branches, "flipt/production/*")
}

func Test_Environment_Key(t *testing.T) {
	env := newTestEnvironment(t, "production")
	assert.Equal(t, "production", env.Key())
}

func Test_Environment_Default(t *testing.T) {
	tests := []struct {
		name      string
		envName   string
		isDefault bool
	}{
		{
			name:      "default environment",
			envName:   "production",
			isDefault: true,
		},
		{
			name:      "non-default environment",
			envName:   "development",
			isDefault: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			logger := zaptest.NewLogger(t)
			ctx := t.Context()
			repo, err := storagegit.NewRepository(ctx, logger)
			require.NoError(t, err)
			storage := fs.NewStorage(logger)
			cfg := &config.EnvironmentConfig{
				Name:    tt.envName,
				Default: tt.isDefault,
			}
			env, err := NewEnvironmentFromRepo(ctx, logger, cfg, repo, storage, evaluation.NoopPublisher, config.TemplatesConfig{})
			require.NoError(t, err)
			assert.Equal(t, tt.isDefault, env.Default())
		})
	}
}

func Test_Environment_Repository(t *testing.T) {
	logger := zaptest.NewLogger(t)
	ctx := t.Context()
	repo, err := storagegit.NewRepository(ctx, logger)
	require.NoError(t, err)
	storage := fs.NewStorage(logger)
	cfg := &config.EnvironmentConfig{Name: "test"}
	env, err := NewEnvironmentFromRepo(ctx, logger, cfg, repo, storage, evaluation.NoopPublisher, config.TemplatesConfig{})
	require.NoError(t, err)

	assert.Equal(t, repo, env.Repository())
}

func Test_Environment_Configuration(t *testing.T) {
	tests := []struct {
		name           string
		cfg            *config.EnvironmentConfig
		base           string
		currentBranch  string
		repoRemote     string
		expectedConfig func(*rpcenvironments.EnvironmentConfiguration)
	}{
		{
			name: "basic configuration",
			cfg: &config.EnvironmentConfig{
				Name: "test",
			},
			currentBranch: "main",
			expectedConfig: func(ec *rpcenvironments.EnvironmentConfiguration) {
				assert.Equal(t, "main", ec.Ref)
				assert.Nil(t, ec.Remote)
				assert.Nil(t, ec.Directory)
				assert.Nil(t, ec.Base)
				assert.Nil(t, ec.Scm)
			},
		},
		{
			name: "configuration with directory",
			cfg: &config.EnvironmentConfig{
				Name:      "test",
				Directory: "config/flipt",
			},
			currentBranch: "main",
			expectedConfig: func(ec *rpcenvironments.EnvironmentConfiguration) {
				assert.Equal(t, "main", ec.Ref)
				assert.NotNil(t, ec.Directory)
				assert.Equal(t, "config/flipt", *ec.Directory)
			},
		},
		{
			name: "configuration with base",
			cfg: &config.EnvironmentConfig{
				Name: "test",
			},
			base:          "production",
			currentBranch: "flipt/production/feature",
			expectedConfig: func(ec *rpcenvironments.EnvironmentConfiguration) {
				assert.Equal(t, "flipt/production/feature", ec.Ref)
				assert.NotNil(t, ec.Base)
				assert.Equal(t, "production", *ec.Base)
			},
		},
		{
			name: "configuration with GitHub SCM",
			cfg: &config.EnvironmentConfig{
				Name: "test",
				SCM: &config.SCMConfig{
					Type: config.GitHubSCMType,
				},
			},
			currentBranch: "main",
			expectedConfig: func(ec *rpcenvironments.EnvironmentConfiguration) {
				assert.NotNil(t, ec.Scm)
				assert.Equal(t, rpcenvironments.SCM_SCM_GITHUB, *ec.Scm)
			},
		},
		{
			name: "configuration with GitLab SCM",
			cfg: &config.EnvironmentConfig{
				Name: "test",
				SCM: &config.SCMConfig{
					Type: config.GitLabSCMType,
				},
			},
			currentBranch: "main",
			expectedConfig: func(ec *rpcenvironments.EnvironmentConfiguration) {
				assert.NotNil(t, ec.Scm)
				assert.Equal(t, rpcenvironments.SCM_SCM_GITLAB, *ec.Scm)
			},
		},
		{
			name: "configuration with Gitea SCM",
			cfg: &config.EnvironmentConfig{
				Name: "test",
				SCM: &config.SCMConfig{
					Type: config.GiteaSCMType,
				},
			},
			currentBranch: "main",
			expectedConfig: func(ec *rpcenvironments.EnvironmentConfiguration) {
				assert.NotNil(t, ec.Scm)
				assert.Equal(t, rpcenvironments.SCM_SCM_GITEA, *ec.Scm)
			},
		},
		{
			name: "configuration with Azure SCM",
			cfg: &config.EnvironmentConfig{
				Name: "test",
				SCM: &config.SCMConfig{
					Type: config.AzureSCMType,
				},
			},
			currentBranch: "main",
			expectedConfig: func(ec *rpcenvironments.EnvironmentConfiguration) {
				assert.NotNil(t, ec.Scm)
				assert.Equal(t, rpcenvironments.SCM_SCM_AZURE, *ec.Scm)
			},
		},
		{
			name: "configuration with BitBucket SCM",
			cfg: &config.EnvironmentConfig{
				Name: "test",
				SCM: &config.SCMConfig{
					Type: config.BitBucketSCMType,
				},
			},
			currentBranch: "main",
			expectedConfig: func(ec *rpcenvironments.EnvironmentConfiguration) {
				assert.NotNil(t, ec.Scm)
				assert.Equal(t, rpcenvironments.SCM_SCM_BITBUCKET, *ec.Scm)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			logger := zaptest.NewLogger(t)
			ctx := t.Context()

			var opts []containers.Option[storagegit.Repository]
			if tt.repoRemote != "" {
				opts = append(opts, storagegit.WithRemote("origin", tt.repoRemote))
			}

			repo, err := storagegit.NewRepository(ctx, logger, opts...)
			require.NoError(t, err)

			storage := fs.NewStorage(logger)
			env, err := NewEnvironmentFromRepo(ctx, logger, tt.cfg, repo, storage, evaluation.NoopPublisher, config.TemplatesConfig{})
			require.NoError(t, err)

			env.currentBranch = tt.currentBranch
			env.base = tt.base

			config := env.Configuration()
			tt.expectedConfig(config)
		})
	}
}

func Test_Environment_DeleteBranch(t *testing.T) {
	env := newTestEnvironment(t, "production")
	ctx := t.Context()

	// Create a branch first
	branchEnv, err := env.Branch(ctx, "flipt/production/test-delete")
	require.NoError(t, err)
	assert.NotNil(t, branchEnv)

	// Verify branch exists in branches map
	env.mu.RLock()
	_, exists := env.branches["test-delete"]
	env.mu.RUnlock()
	assert.True(t, exists)

	// Delete the branch
	err = env.DeleteBranch(ctx, "test-delete")
	require.NoError(t, err)

	// Verify branch is removed from branches map
	env.mu.RLock()
	_, exists = env.branches["test-delete"]
	env.mu.RUnlock()
	assert.False(t, exists)
}

func Test_Environment_EvaluationNamespaceSnapshot(t *testing.T) {
	env := newTestEnvironment(t, "production")
	ctx := t.Context()

	// Get namespace snapshot
	_, err := env.EvaluationNamespaceSnapshot(ctx, "default")
	// Will error because empty snapshot, but shouldn't panic
	assert.Error(t, err)
}

func Test_Environment_EvaluationNamespaceSnapshotSubscribe(t *testing.T) {
	logger := zaptest.NewLogger(t)
	ctx := t.Context()
	repo, err := storagegit.NewRepository(ctx, logger)
	require.NoError(t, err)
	storage := fs.NewStorage(logger)
	cfg := &config.EnvironmentConfig{Name: "production"}

	// Use a real snapshot publisher instead of NoopPublisher for this test
	publisher := evaluation.NewSnapshotPublisher(ctx, logger)
	env, err := NewEnvironmentFromRepo(ctx, logger, cfg, repo, storage, publisher, config.TemplatesConfig{})
	require.NoError(t, err)

	ch := make(chan *rpcevaluation.EvaluationNamespaceSnapshot)
	closer, err := env.EvaluationNamespaceSnapshotSubscribe(ctx, "default", ch)
	require.NoError(t, err)
	assert.NotNil(t, closer)

	// Clean up
	err = closer.Close()
	assert.NoError(t, err)
}

func Test_Environment_Notify(t *testing.T) {
	env := newTestEnvironment(t, "production")
	ctx := t.Context()

	// Test with no hash change
	env.refs[env.currentBranch] = "abc123"
	err := env.Notify(ctx, map[string]string{env.currentBranch: "abc123"})
	require.NoError(t, err)

	// Test with hash change
	err = env.Notify(ctx, map[string]string{env.currentBranch: "def456"})
	require.NoError(t, err)
	assert.Equal(t, "def456", env.refs[env.currentBranch])
}

func Test_Environment_updateSnapshot(t *testing.T) {
	env := newTestEnvironment(t, "production")
	ctx := t.Context()

	// Initial snapshot update
	err := env.updateSnapshot(ctx)
	require.NoError(t, err)

	// Get the current head
	env.mu.RLock()
	initialHead := env.head
	env.mu.RUnlock()

	// Update again with same head (should skip)
	err = env.updateSnapshot(ctx)
	require.NoError(t, err)

	env.mu.RLock()
	secondHead := env.head
	env.mu.RUnlock()

	assert.Equal(t, initialHead, secondHead)
}

func Test_branchEnvIterator(t *testing.T) {
	env := newTestEnvironment(t, "production")
	ctx := t.Context()

	// Create some test branches
	for i := 1; i <= 3; i++ {
		branchName := fmt.Sprintf("flipt/production/test-branch-%d", i)
		err := env.repo.CreateBranchIfNotExists(ctx, branchName, storagegit.WithBase(env.currentBranch))
		require.NoError(t, err)
	}

	// Get branch iterator
	iter, err := env.listBranchEnvs(ctx)
	require.NoError(t, err)

	// Collect all branches
	var branches []*branchEnvConfig
	for cfg := range iter.All() {
		branches = append(branches, cfg)
	}

	// Should have found 3 branches
	assert.Len(t, branches, 3)

	// Check that all branches have correct prefix
	for _, b := range branches {
		assert.Contains(t, b.branch, "flipt/production/")
	}

	// Check for any errors
	assert.NoError(t, iter.Err())
}

func Test_Environment_Branch_GeneratesNameIfEmpty(t *testing.T) {
	env := newTestEnvironment(t, "production")
	ctx := t.Context()

	// Branch with empty name (should generate a random name)
	branchEnv, err := env.Branch(ctx, "")
	require.NoError(t, err)
	assert.NotNil(t, branchEnv)

	// Check that a name was generated
	assert.NotEqual(t, "production", branchEnv.Key())
	assert.NotEmpty(t, branchEnv.Key())

	// Check that the branch was created with the correct prefix
	assert.Contains(t, branchEnv.(*Environment).currentBranch, "flipt/production/")
}

func Test_Environment_Branch_WithSpaces(t *testing.T) {
	env := newTestEnvironment(t, "production")
	ctx := t.Context()

	// Branch with just the name including spaces should be trimmed
	branchEnv, err := env.Branch(ctx, "  spaced-branch  ")
	require.NoError(t, err)
	assert.NotNil(t, branchEnv)
	// The Key() returns just the name part without the prefix
	assert.Equal(t, "spaced-branch", branchEnv.Key())
	// The full branch name should be properly constructed
	assert.Equal(t, "flipt/production/spaced-branch", branchEnv.(*Environment).currentBranch)
}

// newTestEnvironmentWithRemote creates a bare remote repository with one commit
// on main, opens a bare Flipt repository against it and returns an environment
// with the given name that is subscribed to the repository.
func newTestEnvironmentWithRemote(t *testing.T, envName string) (*Environment, *storagegit.Repository) {
	t.Helper()

	logger := zaptest.NewLogger(t)
	ctx := t.Context()

	remoteDir := t.TempDir()
	_, err := git.PlainInit(remoteDir, true, git.WithDefaultBranch(plumbing.NewBranchReferenceName("main")))
	require.NoError(t, err)

	bootstrapDir := t.TempDir()
	bootstrapRepo, err := git.PlainInit(bootstrapDir, false, git.WithDefaultBranch(plumbing.NewBranchReferenceName("main")))
	require.NoError(t, err)
	_, err = bootstrapRepo.CreateRemote(&gitconfig.RemoteConfig{Name: "origin", URLs: []string{remoteDir}})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(bootstrapDir, "init.txt"), []byte("init"), 0o600))
	wt, err := bootstrapRepo.Worktree()
	require.NoError(t, err)
	_, err = wt.Add("init.txt")
	require.NoError(t, err)
	// Local commit.gpgSign=false overrides a host config that would otherwise
	// make go-git refuse this unsigned commit.
	repoCfg, err := bootstrapRepo.Config()
	require.NoError(t, err)
	repoCfg.Commit.GpgSign = gitconfig.OptBoolFalse
	require.NoError(t, bootstrapRepo.SetConfig(repoCfg))
	_, err = wt.Commit("initial commit", &git.CommitOptions{
		Author: &object.Signature{Name: "test", Email: "test@test.com", When: time.Now()},
	})
	require.NoError(t, err)
	require.NoError(t, bootstrapRepo.Push(&git.PushOptions{RemoteName: "origin"}))

	repo, err := storagegit.NewRepository(ctx, logger,
		storagegit.WithFilesystemStorage(t.TempDir()),
		storagegit.WithRemote("origin", remoteDir),
		storagegit.WithSignature("test", "test@test.com"),
	)
	require.NoError(t, err)

	cfg := &config.EnvironmentConfig{Name: envName, Default: true}
	env, err := NewEnvironmentFromRepo(ctx, logger, cfg, repo, fs.NewStorage(logger), evaluation.NoopPublisher, config.TemplatesConfig{})
	require.NoError(t, err)

	repo.Subscribe(env)

	return env, repo
}

// Test_Environment_NameWithSpace is a regression test for
// https://github.com/flipt-io/flipt/issues/6491.
//
// The environment name is used as part of the Git branch names that Flipt
// creates and fetches. A space is not permitted in a Git reference name
// (see git-check-ref-format), so an environment name with a space must not
// stop the server from starting and must not produce invalid branch names.
func Test_Environment_NameWithSpace(t *testing.T) {
	const envName = "Dev Playground"

	t.Run("startup fetch succeeds", func(t *testing.T) {
		env, repo := newTestEnvironmentWithRemote(t, envName)

		// this is the fetch that runs when the environment store is initialized
		require.NoError(t, repo.Fetch(t.Context()))

		// the API key of the environment is still the configured name
		assert.Equal(t, envName, env.Key())
	})

	t.Run("branches use a git-safe prefix", func(t *testing.T) {
		env, repo := newTestEnvironmentWithRemote(t, envName)

		branchEnv, err := env.Branch(t.Context(), "my feature")
		require.NoError(t, err)
		assert.Equal(t, "my-feature", branchEnv.Key())

		gitBranch := branchEnv.(*Environment).currentBranch
		assert.Equal(t, "flipt/Dev-Playground/my-feature", gitBranch)
		require.NoError(t, plumbing.NewBranchReferenceName(gitBranch).Validate(),
			"branch %q must be a valid git reference name", gitBranch)

		resp, err := env.ListBranches(t.Context())
		require.NoError(t, err)
		require.Len(t, resp.Branches, 1)
		assert.Equal(t, "my-feature", resp.Branches[0].Key)
		assert.Equal(t, gitBranch, resp.Branches[0].Ref)
		assert.Equal(t, envName, resp.Branches[0].EnvironmentKey)

		// the branch now exists on the remote, so the poller fetches it
		require.NoError(t, repo.Fetch(t.Context()))

		require.NoError(t, env.DeleteBranch(t.Context(), "my-feature"))
	})
}

type snapshotReadyRecorder struct {
	keys []string
}

func (r *snapshotReadyRecorder) ReportSnapshotReady(envKey string) {
	r.keys = append(r.keys, envKey)
}

func Test_Environment_HasSnapshot_EventDriven(t *testing.T) {
	logger := zaptest.NewLogger(t)
	ctx := t.Context()
	repo, err := storagegit.NewRepository(ctx, logger)
	require.NoError(t, err)

	recorder := &snapshotReadyRecorder{}
	env, err := NewEnvironmentFromRepo(ctx, logger,
		&config.EnvironmentConfig{Name: "test"},
		repo, fs.NewStorage(logger),
		evaluation.NewSnapshotPublisher(ctx, logger),
		config.TemplatesConfig{},
		WithSnapshotReadyReporter(recorder))
	require.NoError(t, err)

	// Empty repository still builds a valid (empty) snapshot on startup.
	require.True(t, env.HasSnapshot(), "environment should be ready after successful initial snapshot")
	require.Contains(t, recorder.keys, "test", "reporter should receive exactly the environment key")

	store, err := env.EvaluationStore()
	require.NoError(t, err)
	require.NotNil(t, store)
}

func Test_Environment_HasSnapshot_NoReporter(t *testing.T) {
	env := newTestEnvironment(t, "production")
	require.True(t, env.HasSnapshot(), "environment without reporter should still track readiness")
}

// Test_Environment_SnapshotStoredBeforePublish is a regression test for
// https://github.com/flipt-io/flipt/issues/6588.
//
// A subscriber that is notified of a new snapshot and immediately reads the
// environment's current snapshot (what the GET snapshot endpoint serves) must
// see the snapshot it was just notified about.
func Test_Environment_SnapshotStoredBeforePublish(t *testing.T) {
	logger := zaptest.NewLogger(t)
	ctx := t.Context()
	repo, err := storagegit.NewRepository(ctx, logger)
	require.NoError(t, err)

	publisher := evaluation.NewSnapshotPublisher(ctx, logger, evaluation.WithTimeout(5*time.Second))
	env, err := NewEnvironmentFromRepo(ctx, logger, &config.EnvironmentConfig{Name: "production"}, repo, fs.NewStorage(logger), publisher, config.TemplatesConfig{})
	require.NoError(t, err)

	const ns = "team-a"
	// ch1 = the SSE client; ch2 = another (slower) subscriber.
	ch1 := make(chan *rpcevaluation.EvaluationNamespaceSnapshot)
	ch2 := make(chan *rpcevaluation.EvaluationNamespaceSnapshot)
	c1, err := env.EvaluationNamespaceSnapshotSubscribe(ctx, ns, ch1)
	require.NoError(t, err)
	defer c1.Close()
	c2, err := env.EvaluationNamespaceSnapshotSubscribe(ctx, ns, ch2)
	require.NoError(t, err)
	defer c2.Close()

	rev := ""
	if resp, err := env.ListNamespaces(ctx); err == nil && resp != nil {
		rev = resp.Revision
	}
	_, err = env.CreateNamespace(ctx, rev, &rpcenvironments.Namespace{Key: ns, Name: "Team A"})
	require.NoError(t, err)

	type observed struct {
		published string
		served    string
		getErr    error
	}
	done := make(chan observed, 1)
	go func() {
		pub := <-ch1 // the "refetchEvaluation" hint arrives
		// the client immediately GETs the snapshot endpoint
		got, gerr := env.EvaluationNamespaceSnapshot(ctx, ns)
		o := observed{published: pub.Digest, getErr: gerr}
		if got != nil {
			o.served = got.Digest
		}
		<-ch2 // let the other subscriber drain so Publish can return
		done <- o
	}()

	require.NoError(t, env.updateSnapshot(ctx))

	o := <-done
	t.Logf("published digest=%q served digest=%q getErr=%v", o.published, o.served, o.getErr)
	require.NoError(t, o.getErr, "GET after publish should serve the published snapshot")
	assert.Equal(t, o.published, o.served, "GET after publish served a stale snapshot")
}

type errPublisher struct {
	evaluation.SnapshotPublisher
	err error
}

func (p *errPublisher) Publish(*storagefs.Snapshot) error {
	return p.err
}

func Test_Environment_updateSnapshot_PublishErrorIgnored(t *testing.T) {
	logger := zaptest.NewLogger(t)
	ctx := t.Context()
	repo, err := storagegit.NewRepository(ctx, logger)
	require.NoError(t, err)
	t.Cleanup(func() { _ = repo.Close() })

	recorder := &snapshotReadyRecorder{}
	env, err := NewEnvironmentFromRepo(ctx, logger,
		&config.EnvironmentConfig{Name: "production"},
		repo, fs.NewStorage(logger),
		evaluation.NoopPublisher,
		config.TemplatesConfig{},
		WithSnapshotReadyReporter(recorder))
	require.NoError(t, err)

	const publishErr = "publish failed"
	env.publisher = &errPublisher{err: errors.New(publishErr)}
	env.snapshotReady.Store(false)

	rev := ""
	if resp, err := env.ListNamespaces(ctx); err == nil && resp != nil {
		rev = resp.Revision
	}
	_, err = env.CreateNamespace(ctx, rev, &rpcenvironments.Namespace{Key: "team-a", Name: "Team A"})
	require.NoError(t, err)

	require.NoError(t, env.updateSnapshot(ctx))
	assert.True(t, env.HasSnapshot())
	assert.Contains(t, recorder.keys, "production")

	got, err := env.EvaluationNamespaceSnapshot(ctx, "team-a")
	require.NoError(t, err)
	require.NotNil(t, got)
}
