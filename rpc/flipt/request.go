package flipt

const (
	DefaultEnvironment = "default"
	DefaultNamespace   = "default"
)

type Requester interface {
	Request() []Request
}

// ScopeType represents the level at which the action is being performed
type ScopeType string

const (
	ScopeEnvironment    ScopeType = "environment"    // Operations within an environment
	ScopeNamespace      ScopeType = "namespace"      // Operations within a namespace
	ScopeAuthentication ScopeType = "authentication" // Managing authentications; not bound to an environment or namespace
)

// Resource represents what resource or parent resource is being acted on.
type Resource string

// Action represents the action being taken on the resource.
type Action string

const (

	// Actions that can be performed
	ActionCreate Action = "create"
	ActionRead   Action = "read"
	ActionUpdate Action = "update"
	ActionDelete Action = "delete"
	// ActionEvaluate is the action for evaluating flags. It is separate from
	// read so policies can grant evaluation without granting management reads.
	ActionEvaluate Action = "evaluate"
)

// EvaluationType is the kind of evaluate request, so policies can tell them apart.
type EvaluationType string

const (
	// EvaluationTypeEvaluate is for evaluating flags and returning the results.
	EvaluationTypeEvaluate EvaluationType = "evaluate"
	// EvaluationTypeSnapshot is for downloading a namespace's evaluation rules,
	// as client-side SDKs do.
	EvaluationTypeSnapshot EvaluationType = "snapshot"
	// EvaluationTypeWatch is for subscribing to change notifications for a
	// namespace's flags, as the OFREP event stream does. The notifications
	// carry neither evaluation rules nor results.
	EvaluationTypeWatch EvaluationType = "watch"
)

// Request represents an authorization request
type Request struct {
	// Scope represents the level at which the action is being performed
	Scope ScopeType `json:"scope,omitempty"`
	// Environment is the environment in which the action is being performed
	Environment *string `json:"environment,omitempty"`
	// Namespace is the namespace in which the action is being performed
	Namespace *string `json:"namespace,omitempty"`
	// Action is the action being performed
	Action Action `json:"action,omitempty"`
	// EvaluationType is the kind of evaluate request, set when Action is evaluate
	EvaluationType EvaluationType `json:"evaluation_type,omitempty"`
	// Evaluation is what a flag evaluation request asks Flipt to evaluate
	Evaluation *Evaluation `json:"evaluation,omitempty"`
}

// Evaluation is what a flag evaluation request asks Flipt to evaluate.
type Evaluation struct {
	// FlagKey is empty for bulk requests, which evaluate several flags
	FlagKey  string `json:"flag_key"`
	EntityID string `json:"entity_id"`
	// Context holds the request's evaluation context. The authorization
	// middleware keeps only the fields configured in
	// authorization.evaluation_context_fields.
	Context map[string]string `json:"context"`
}

// NewRequest creates a new Request with the given parameters
func NewRequest(scope ScopeType, a Action, opts ...func(*Request)) Request {
	req := Request{
		Scope:       scope,
		Environment: ptr(DefaultEnvironment),
		Action:      a,
	}

	if scope == ScopeNamespace {
		req.Namespace = ptr(DefaultNamespace)
	}

	for _, opt := range opts {
		opt(&req)
	}

	return req
}

// Option functions for Request

func WithEnvironment(env string) func(*Request) {
	return func(r *Request) {
		if env != "" {
			r.Environment = &env
		}
	}
}

func WithNamespace(ns string) func(*Request) {
	return func(r *Request) {
		if ns != "" {
			r.Namespace = &ns
		}
	}
}

func WithEvaluation(flagKey, entityID string, evaluationContext map[string]string) func(*Request) {
	return func(r *Request) {
		r.Evaluation = &Evaluation{FlagKey: flagKey, EntityID: entityID, Context: evaluationContext}
	}
}

func WithNoEnvironment() func(*Request) {
	return func(r *Request) {
		r.Environment = nil
	}
}

func WithNoNamespace() func(*Request) {
	return func(r *Request) {
		r.Namespace = nil
	}
}

func ptr[T any](v T) *T {
	return &v
}

func (req *ListFlagRequest) Request() []Request {
	return []Request{
		// Reading any resource in a namespace
		NewRequest(ScopeNamespace, ActionRead,
			WithEnvironment(req.EnvironmentKey),
			WithNamespace(req.NamespaceKey)),
	}
}
