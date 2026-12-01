package grpc_middleware

import (
	"context"
	"slices"

	"go.flipt.io/flipt/errors"
	"go.flipt.io/flipt/internal/common"
	"go.flipt.io/flipt/internal/containers"
	authmiddlewaregrpc "go.flipt.io/flipt/internal/server/authn/middleware/grpc"
	"go.flipt.io/flipt/internal/server/authz"
	servercommon "go.flipt.io/flipt/internal/server/common"
	"go.flipt.io/flipt/rpc/flipt"
	authrpc "go.flipt.io/flipt/rpc/flipt/auth"
	"go.flipt.io/flipt/rpc/flipt/ofrep"
	"go.flipt.io/flipt/rpc/v2/environments"
	rpcevaluationv2 "go.flipt.io/flipt/rpc/v2/evaluation"
	"go.uber.org/zap"
	"google.golang.org/grpc"
)

// SkipsAuthorizationServer is a grpc.Server which should always skip authentication.
type SkipsAuthorizationServer interface {
	SkipsAuthorization(ctx context.Context) bool
}

// InterceptorOptions configure the basic AuthzUnaryInterceptors
type InterceptorOptions struct {
	skippedServers          []any
	evaluationContextFields []string
}

// methods which should always skip authorization
var skippedMethods = map[string]any{
	// callers can always inspect, expire and revoke their own authentication
	authrpc.AuthenticationService_GetAuthenticationSelf_FullMethodName:    struct{}{},
	authrpc.AuthenticationService_ExpireAuthenticationSelf_FullMethodName: struct{}{},
	authrpc.AuthenticationService_RevokeAuthenticationSelf_FullMethodName: struct{}{},
}

func skipped(ctx context.Context, info *grpc.UnaryServerInfo, o InterceptorOptions) bool {
	if skippedServer(ctx, info.Server) {
		return true
	}

	// skip authz for any preconfigured methods
	if _, ok := skippedMethods[info.FullMethod]; ok {
		return true
	}

	// TODO: refactor to remove this check
	return slices.Contains(o.skippedServers, info.Server)
}

func skippedServer(ctx context.Context, server any) bool {
	// if we skip authentication then we must skip authorization
	if skipSrv, ok := server.(authmiddlewaregrpc.SkipsAuthenticationServer); ok && skipSrv.SkipsAuthentication(ctx) {
		return true
	}

	if skipSrv, ok := server.(SkipsAuthorizationServer); ok && skipSrv.SkipsAuthorization(ctx) {
		return true
	}

	return false
}

func skippedStream(ctx context.Context, srv any, info *grpc.StreamServerInfo, o InterceptorOptions) bool {
	if skippedServer(ctx, srv) {
		return true
	}

	if _, ok := skippedMethods[info.FullMethod]; ok {
		return true
	}

	return slices.Contains(o.skippedServers, srv)
}

// WithServerSkipsAuthorization can be used to configure an auth unary interceptor
// which skips authorization when the provided server instance matches the intercepted
// calls parent server instance.
// This allows the caller to registers servers which explicitly skip authorization (e.g. OIDC).
func WithServerSkipsAuthorization(server any) containers.Option[InterceptorOptions] {
	return func(o *InterceptorOptions) {
		o.skippedServers = append(o.skippedServers, server)
	}
}

// WithEvaluationContextFields sets the evaluation context fields passed to the
// policy. Other fields are left out of the policy input.
func WithEvaluationContextFields(fields []string) containers.Option[InterceptorOptions] {
	return func(o *InterceptorOptions) {
		o.evaluationContextFields = fields
	}
}

var errUnauthorized = errors.ErrUnauthorizedf("permission denied")

// authorizationRequest derives the action from the RPC method because create and
// update RPCs share the same protobuf request messages, and the evaluation type
// because snapshot RPCs return a namespace's rules or change notifications
// rather than evaluation results.
func authorizationRequest(ctx context.Context, fullMethod string, request flipt.Request) flipt.Request {
	switch fullMethod {
	case environments.EnvironmentsService_CreateNamespace_FullMethodName,
		environments.EnvironmentsService_CreateResource_FullMethodName:
		request.Action = flipt.ActionCreate
	case rpcevaluationv2.ClientEvaluationService_EvaluationSnapshotNamespace_FullMethodName:
		request.EvaluationType = flipt.EvaluationTypeSnapshot
	case rpcevaluationv2.ClientEvaluationService_EvaluationSnapshotNamespaceStream_FullMethodName:
		// The OFREP event stream alias only sends change notifications, never
		// the snapshot itself.
		if servercommon.IsOFREPStreamRequest(ctx) {
			request.EvaluationType = flipt.EvaluationTypeWatch
		} else {
			request.EvaluationType = flipt.EvaluationTypeSnapshot
		}
	}

	if request.Action == flipt.ActionEvaluate && request.EvaluationType == "" {
		request.EvaluationType = flipt.EvaluationTypeEvaluate
	}

	return request
}

func AuthorizationRequiredInterceptor(logger *zap.Logger, policyVerifier authz.Verifier, o ...containers.Option[InterceptorOptions]) grpc.UnaryServerInterceptor {
	var opts InterceptorOptions
	containers.ApplyAll(&opts, o...)

	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		// skip authz for any preconfigured servers
		if skipped(ctx, info, opts) {
			logger.Debug("skipping authorization for server", zap.String("method", info.FullMethod))
			return handler(ctx, req)
		}

		ctx, err := authorize(ctx, logger, policyVerifier, opts.evaluationContextFields, info.FullMethod, req)
		if err != nil {
			return ctx, err
		}

		return handler(ctx, req)
	}
}

// AuthorizationRequiredStreamInterceptor enforces authorization for streaming
// RPCs (e.g. EvaluationSnapshotNamespaceStream). The request message is only
// available via RecvMsg, so authorization runs on the first received message.
func AuthorizationRequiredStreamInterceptor(logger *zap.Logger, policyVerifier authz.Verifier, o ...containers.Option[InterceptorOptions]) grpc.StreamServerInterceptor {
	var opts InterceptorOptions
	containers.ApplyAll(&opts, o...)

	return func(srv any, stream grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		if skippedStream(stream.Context(), srv, info, opts) {
			logger.Debug("skipping authorization for server", zap.String("method", info.FullMethod))
			return handler(srv, stream)
		}

		return handler(srv, &authorizeStream{
			ServerStream:            stream,
			logger:                  logger,
			policyVerifier:          policyVerifier,
			evaluationContextFields: opts.evaluationContextFields,
			fullMethod:              info.FullMethod,
		})
	}
}

// authorizeStream authorizes the first message received on a server stream.
type authorizeStream struct {
	grpc.ServerStream
	logger                  *zap.Logger
	policyVerifier          authz.Verifier
	evaluationContextFields []string
	fullMethod              string
	ctx                     context.Context
	authorized              bool
}

func (s *authorizeStream) RecvMsg(m any) error {
	if err := s.ServerStream.RecvMsg(m); err != nil {
		return err
	}

	if s.authorized {
		return nil
	}

	ctx, err := authorize(s.ServerStream.Context(), s.logger, s.policyVerifier, s.evaluationContextFields, s.fullMethod, m)
	if err != nil {
		return err
	}

	s.ctx = ctx
	s.authorized = true
	return nil
}

func (s *authorizeStream) Context() context.Context {
	if s.ctx != nil {
		return s.ctx
	}
	return s.ServerStream.Context()
}

// requestsFor derives authorization requests for req. OFREP requests carry no
// namespace/environment fields; their scope comes from the Flipt headers
// already placed on ctx by FliptHeadersInterceptor.
func requestsFor(ctx context.Context, req any) ([]flipt.Request, bool) {
	if requester, ok := req.(flipt.Requester); ok {
		return requester.Request(), true
	}

	// OFREP evaluates flags for the OpenFeature targeting key in the context.
	var evaluation func(*flipt.Request)
	switch r := req.(type) {
	case *ofrep.EvaluateFlagRequest:
		evaluation = flipt.WithEvaluation(r.GetKey(), r.GetContext()["targetingKey"], r.GetContext())
	case *ofrep.EvaluateBulkRequest:
		evaluation = flipt.WithEvaluation("", r.GetContext()["targetingKey"], r.GetContext())
	default:
		return nil, false
	}

	env, _ := common.FliptEnvironmentFromContext(ctx)
	ns, _ := common.FliptNamespaceFromContext(ctx)
	return []flipt.Request{
		flipt.NewRequest(flipt.ScopeNamespace, flipt.ActionEvaluate,
			flipt.WithEnvironment(env),
			flipt.WithNamespace(ns),
			evaluation),
	}, true
}

// selectFields returns the fields of m named in fields.
func selectFields(m map[string]string, fields []string) map[string]string {
	selected := make(map[string]string, len(fields))
	for _, field := range fields {
		if v, ok := m[field]; ok {
			selected[field] = v
		}
	}
	return selected
}

func authorize(ctx context.Context, logger *zap.Logger, policyVerifier authz.Verifier, evaluationContextFields []string, fullMethod string, req any) (context.Context, error) {
	ctx = authz.ContextWithAuthorizationRequired(ctx)

	requests, ok := requestsFor(ctx, req)
	if !ok {
		logger.Error("unsupported request type for authorization", zap.String("method", fullMethod))
		return ctx, errUnauthorized
	}

	auth := authmiddlewaregrpc.GetAuthenticationFrom(ctx)
	if auth == nil {
		var env, ns *string
		if len(requests) == 1 {
			env = requests[0].Environment
			ns = requests[0].Namespace
		}
		logger.Warn("unauthorized",
			zap.String("reason", "authentication required"),
			zap.Stringp("environment", env),
			zap.Stringp("namespace", ns))
		return ctx, errUnauthorized
	}

	for _, request := range requests {
		request = authorizationRequest(ctx, fullMethod, request)
		if request.Evaluation != nil {
			evaluation := *request.Evaluation
			evaluation.Context = selectFields(evaluation.Context, evaluationContextFields)
			request.Evaluation = &evaluation
		}

		// Convert the request and authentication to plain Go values once so
		// the policy engine can consume them without converting structs on
		// every evaluation.
		input := authz.Input(request, auth)

		allowed, err := policyVerifier.IsAllowed(ctx, input)
		if err != nil {
			logger.Error("unauthorized", zap.Error(err))
			return ctx, errUnauthorized
		}

		switch fullMethod {
		case environments.EnvironmentsService_ListEnvironments_FullMethodName:
			viewableEnvironments, err := policyVerifier.ViewableEnvironments(ctx, input)
			if err != nil {
				logger.Error("unauthorized", zap.Error(err))
				return ctx, errUnauthorized
			}

			// A non-empty viewable scope authorizes a partial list even when the
			// request itself is not allowed (there is no environment on a list
			// request to evaluate). An empty scope is still passed to the handler
			// so the endpoint can return an empty list rather than fail open.
			// Policies that do not define the optional scope must explicitly
			// allow the list request itself; otherwise any authenticated caller
			// could list every environment regardless of allow.
			if viewableEnvironments == nil {
				if !allowed {
					logger.Warn("unauthorized",
						zap.String("reason", "permission denied"),
						zap.Stringp("environment", request.Environment),
						zap.Stringp("namespace", request.Namespace),
						zap.String("auth_id", auth.GetId()),
						zap.String("auth_method", auth.GetMethod().String()))
					return ctx, errUnauthorized
				}
				viewableEnvironments = []string{"*"}
			}
			ctx = context.WithValue(ctx, authz.EnvironmentsKey, viewableEnvironments)
			continue
		case environments.EnvironmentsService_ListNamespaces_FullMethodName:
			if request.Environment == nil {
				logger.Warn("unauthorized",
					zap.String("reason", "permission denied"),
					zap.Stringp("environment", request.Environment),
					zap.Stringp("namespace", request.Namespace),
					zap.String("auth_id", auth.GetId()),
					zap.String("auth_method", auth.GetMethod().String()))
				return ctx, errUnauthorized
			}

			viewableEnvironments, err := policyVerifier.ViewableEnvironments(ctx, input)
			if err != nil {
				logger.Error("unauthorized", zap.Error(err))
				return ctx, errUnauthorized
			}

			// A namespace list must not expose an environment hidden by the
			// environment scope, even when the namespace scope is undefined
			// or wildcard.
			if viewableEnvironments != nil && !slices.Contains(viewableEnvironments, "*") && !slices.Contains(viewableEnvironments, *request.Environment) {
				logger.Warn("unauthorized",
					zap.String("reason", "permission denied"),
					zap.Stringp("environment", request.Environment),
					zap.Stringp("namespace", request.Namespace),
					zap.String("auth_id", auth.GetId()),
					zap.String("auth_method", auth.GetMethod().String()))
				return ctx, errUnauthorized
			}

			viewableNamespaces, err := policyVerifier.ViewableNamespaces(ctx, *request.Environment, input)
			if err != nil {
				logger.Error("unauthorized", zap.Error(err))
				return ctx, errUnauthorized
			}

			logger.Debug("policy namespaces evaluation", zap.Any("namespaces", viewableNamespaces))
			// As with environments, preserve partial access but always attach a
			// scope, including an empty one, so the endpoint cannot fail open.
			// Policies that do not define the optional scope must explicitly
			// allow the list request itself instead of falling back to an
			// unrestricted list.
			if viewableNamespaces == nil {
				if !allowed {
					logger.Warn("unauthorized",
						zap.String("reason", "permission denied"),
						zap.Stringp("environment", request.Environment),
						zap.Stringp("namespace", request.Namespace),
						zap.String("auth_id", auth.GetId()),
						zap.String("auth_method", auth.GetMethod().String()))
					return ctx, errUnauthorized
				}
				viewableNamespaces = []string{"*"}
			}
			ctx = context.WithValue(ctx, authz.NamespacesKey, viewableNamespaces)
			continue
		}

		if !allowed {
			logger.Warn("unauthorized",
				zap.String("reason", "permission denied"),
				zap.Stringp("environment", request.Environment),
				zap.Stringp("namespace", request.Namespace),
				zap.String("auth_id", auth.GetId()),
				zap.String("auth_method", auth.GetMethod().String()))
			return ctx, errUnauthorized
		}
	}

	return ctx, nil
}
