package grpc_middleware

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	grpcinterceptors "github.com/grpc-ecosystem/go-grpc-middleware/v2/interceptors"
	grpclogging "github.com/grpc-ecosystem/go-grpc-middleware/v2/interceptors/logging"
	"go.flipt.io/flipt/errors"
	flipt "go.flipt.io/flipt/rpc/flipt"
	"go.uber.org/zap"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	cctx "go.flipt.io/flipt/internal/common"
	"go.flipt.io/flipt/internal/server/common"
	"go.flipt.io/flipt/rpc/flipt/evaluation"
	rpcevaluationv2 "go.flipt.io/flipt/rpc/v2/evaluation"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type validatable struct {
	err error
}

func (v *validatable) Validate() error {
	return v.err
}

type mockStream struct {
	grpc.ServerStream
	ctx context.Context
}

func (m *mockStream) Context() context.Context { return m.ctx }

// recvStream hands the configured message to the first RecvMsg call, which is
// how the server stream wrapper receives the request before authorization.
type recvStream struct {
	grpc.ServerStream
	ctx context.Context
	msg any
}

func (m *recvStream) Context() context.Context { return m.ctx }

func (m *recvStream) RecvMsg(msg any) error {
	target, ok := msg.(*rpcevaluationv2.EvaluationNamespaceSnapshotStreamRequest)
	source, isSource := m.msg.(*rpcevaluationv2.EvaluationNamespaceSnapshotStreamRequest)
	if !ok || !isSource {
		return nil
	}

	target.Key = source.GetKey()
	target.EnvironmentKey = source.GetEnvironmentKey()
	return nil
}

func TestValidationUnaryInterceptor(t *testing.T) {
	tests := []struct {
		name       string
		req        any
		wantCalled int
	}{
		{
			name:       "does not implement Validate",
			req:        struct{}{},
			wantCalled: 1,
		},
		{
			name:       "implements validate no error",
			req:        &validatable{},
			wantCalled: 1,
		},
		{
			name: "implements validate error",
			req:  &validatable{err: errors.New("invalid")},
		},
	}

	for _, tt := range tests {
		var (
			req        = tt.req
			wantCalled = tt.wantCalled
			called     int
		)

		t.Run(tt.name, func(t *testing.T) {
			handler := grpc.UnaryHandler(func(ctx context.Context, req any) (any, error) {
				called++
				return nil, nil
			})

			_, _ = ValidationUnaryInterceptor(t.Context(), req, nil, handler)
			assert.Equal(t, wantCalled, called)
		})
	}
}

func TestErrorUnaryInterceptor(t *testing.T) {
	tests := []struct {
		name     string
		wantErr  error
		wantCode codes.Code
	}{
		{
			name:     "not found error",
			wantErr:  errors.ErrNotFound("foo"),
			wantCode: codes.NotFound,
		},
		{
			name:     "deadline exceeded error",
			wantErr:  fmt.Errorf("foo: %w", context.DeadlineExceeded),
			wantCode: codes.DeadlineExceeded,
		},
		{
			name:     "context cancelled error",
			wantErr:  fmt.Errorf("foo: %w", context.Canceled),
			wantCode: codes.Canceled,
		},
		{
			name:     "invalid error",
			wantErr:  errors.ErrInvalid("foo"),
			wantCode: codes.InvalidArgument,
		},
		{
			name:     "invalid field",
			wantErr:  errors.InvalidFieldError("bar", "is wrong"),
			wantCode: codes.InvalidArgument,
		},
		{
			name:     "empty field",
			wantErr:  errors.EmptyFieldError("bar"),
			wantCode: codes.InvalidArgument,
		},
		{
			name:     "unauthenticated error",
			wantErr:  errors.ErrUnauthenticatedf("user %q not found", "foo"),
			wantCode: codes.Unauthenticated,
		},
		{
			name:     "unauthorized error",
			wantErr:  errors.ErrUnauthorizedf("user %q not authorized, missing role", "foo"),
			wantCode: codes.PermissionDenied,
		},
		{
			name:     "already exists error",
			wantErr:  errors.ErrAlreadyExists("foo"),
			wantCode: codes.AlreadyExists,
		},
		{
			name:     "conflict error",
			wantErr:  errors.ErrConflict("foo"),
			wantCode: codes.Aborted,
		},
		{
			name:     "not implemented error",
			wantErr:  errors.ErrNotImplemented("foo"),
			wantCode: codes.Unimplemented,
		},
		{
			name:     "not modified error",
			wantCode: codes.OK,
		},
		{
			name:     "other error",
			wantErr:  errors.New("foo"),
			wantCode: codes.Internal,
		},
		{
			name: "no error",
		},
	}

	for _, tt := range tests {
		var (
			wantErr  = tt.wantErr
			wantCode = tt.wantCode
		)

		t.Run(tt.name, func(t *testing.T) {
			handler := grpc.UnaryHandler(func(ctx context.Context, req any) (any, error) {
				return nil, wantErr
			})

			_, err := ErrorUnaryInterceptor(t.Context(), nil, nil, handler)
			if wantErr != nil {
				require.Error(t, err)
				status := status.Convert(err)
				assert.Equal(t, wantCode, status.Code())
				return
			}

			require.NoError(t, err)
		})
	}
}

func TestErrorStreamInterceptor(t *testing.T) {
	tests := []struct {
		name     string
		wantErr  error
		wantCode codes.Code
	}{
		{
			name:     "not found error",
			wantErr:  errors.ErrNotFound("foo"),
			wantCode: codes.NotFound,
		},
		{
			name:     "deadline exceeded error",
			wantErr:  fmt.Errorf("foo: %w", context.DeadlineExceeded),
			wantCode: codes.DeadlineExceeded,
		},
		{
			name:     "context cancelled error",
			wantErr:  fmt.Errorf("foo: %w", context.Canceled),
			wantCode: codes.Canceled,
		},
		{
			name:     "invalid error",
			wantErr:  errors.ErrInvalid("foo"),
			wantCode: codes.InvalidArgument,
		},
		{
			name:     "invalid field",
			wantErr:  errors.InvalidFieldError("bar", "is wrong"),
			wantCode: codes.InvalidArgument,
		},
		{
			name:     "empty field",
			wantErr:  errors.EmptyFieldError("bar"),
			wantCode: codes.InvalidArgument,
		},
		{
			name:     "unauthenticated error",
			wantErr:  errors.ErrUnauthenticatedf("user %q not found", "foo"),
			wantCode: codes.Unauthenticated,
		},
		{
			name:     "unauthorized error",
			wantErr:  errors.ErrUnauthorizedf("user %q not authorized, missing role", "foo"),
			wantCode: codes.PermissionDenied,
		},
		{
			name:     "unauthorized error",
			wantErr:  errors.ErrUnauthorizedf("user %q not authorized, missing role", "foo"),
			wantCode: codes.PermissionDenied,
		},
		{
			name:     "already exists error",
			wantErr:  errors.ErrAlreadyExists("foo"),
			wantCode: codes.AlreadyExists,
		},
		{
			name:     "conflict error",
			wantErr:  errors.ErrConflict("foo"),
			wantCode: codes.Aborted,
		},
		{
			name:     "not implemented error",
			wantErr:  errors.ErrNotImplemented("foo"),
			wantCode: codes.Unimplemented,
		},
		{
			name:     "not modified error",
			wantCode: codes.OK,
		},
		{
			name:     "other error",
			wantErr:  errors.New("foo"),
			wantCode: codes.Internal,
		},
		{
			name: "no error",
		},
	}

	for _, tt := range tests {
		var (
			wantErr  = tt.wantErr
			wantCode = tt.wantCode
		)

		called := false
		t.Run(tt.name, func(t *testing.T) {
			handler := grpc.StreamHandler(func(srv any, stream grpc.ServerStream) error {
				called = true
				return wantErr
			})

			stream := &mockStream{ctx: t.Context()}
			info := &grpc.StreamServerInfo{}

			err := ErrorStreamInterceptor(nil, stream, info, handler)
			if wantErr != nil {
				require.Error(t, err)
				status := status.Convert(err)
				assert.Equal(t, wantCode, status.Code())
				return
			}

			require.NoError(t, err)
			assert.True(t, called)
		})
	}
}

func TestFliptHeadersUnaryInterceptor(t *testing.T) {
	type want struct {
		environment string
		namespace   string
	}

	tests := []struct {
		name string
		md   metadata.MD
		want want
	}{
		{
			name: "no flipt environment",
			want: want{
				environment: flipt.DefaultEnvironment,
				namespace:   flipt.DefaultNamespace,
			},
		},
		{
			name: "flipt environment",
			md:   metadata.New(map[string]string{common.HeaderFliptEnvironment: "foo"}),
			want: want{
				environment: "foo",
				namespace:   flipt.DefaultNamespace,
			},
		},
		{
			name: "no flipt namespace",
			want: want{
				environment: flipt.DefaultEnvironment,
				namespace:   flipt.DefaultNamespace,
			},
		},
		{
			name: "flipt namespace",
			md:   metadata.New(map[string]string{common.HeaderFliptNamespace: "bar"}),
			want: want{
				environment: flipt.DefaultEnvironment,
				namespace:   "bar",
			},
		},
		{
			name: "flipt environment and namespace",
			md:   metadata.New(map[string]string{common.HeaderFliptEnvironment: "foo", common.HeaderFliptNamespace: "bar"}),
			want: want{
				environment: "foo",
				namespace:   "bar",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := t.Context()
			if tt.md != nil {
				ctx = metadata.NewIncomingContext(ctx, tt.md)
			}

			//nolint:all
			handler := grpc.UnaryHandler(func(ctx context.Context, req any) (any, error) {
				environment, _ := cctx.FliptEnvironmentFromContext(ctx)
				assert.Equal(t, tt.want.environment, environment)

				namespace, _ := cctx.FliptNamespaceFromContext(ctx)
				assert.Equal(t, tt.want.namespace, namespace)
				return nil, nil
			})

			_, err := FliptHeadersUnaryInterceptor(zap.NewNop())(ctx, nil, nil, handler)
			require.NoError(t, err)
		})
	}
}

func TestFliptHeadersUnaryInterceptor_ListFlagsEnvironment(t *testing.T) {
	tests := []struct {
		name           string
		md             metadata.MD
		environmentKey string
		want           string
	}{
		{
			name:           "header overrides request environment",
			md:             metadata.New(map[string]string{common.HeaderFliptEnvironment: "production"}),
			environmentKey: "default",
			want:           "production",
		},
		{
			name: "header sets blank request environment",
			md:   metadata.New(map[string]string{common.HeaderFliptEnvironment: "production"}),
			want: "production",
		},
		{
			name:           "no header keeps request environment",
			md:             metadata.New(map[string]string{common.HeaderFliptNamespace: "bar"}),
			environmentKey: "default",
			want:           "default",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := metadata.NewIncomingContext(t.Context(), tt.md)
			req := &flipt.ListFlagRequest{EnvironmentKey: tt.environmentKey, NamespaceKey: "default"}

			called := false
			_, err := FliptHeadersUnaryInterceptor(zap.NewNop())(ctx, req, nil, func(_ context.Context, req any) (any, error) {
				called = true
				r, ok := req.(*flipt.ListFlagRequest)
				require.True(t, ok)
				assert.Equal(t, tt.want, r.EnvironmentKey)

				// authorization derives its input from Request(), so it must
				// see the same environment that the handler serves
				requests := r.Request()
				require.Len(t, requests, 1)
				require.NotNil(t, requests[0].Environment)
				assert.Equal(t, tt.want, *requests[0].Environment)
				return nil, nil
			})

			require.NoError(t, err)
			assert.True(t, called)
		})
	}
}

// TestFliptHeadersUnaryInterceptor_SnapshotEnvironment covers the legacy
// /internal/v1/evaluation/snapshot/namespace/{key} route, which has no
// environment_key path parameter. The client SDK sends the environment in the
// X-Flipt-Environment header instead, so authorization and the handler must
// both resolve the same environment from that header.
func TestFliptHeadersUnaryInterceptor_SnapshotEnvironment(t *testing.T) {
	tests := []struct {
		name           string
		md             metadata.MD
		environmentKey string
		want           string
	}{
		{
			name:           "header sets blank snapshot environment",
			md:             metadata.New(map[string]string{common.HeaderFliptEnvironment: "stage"}),
			environmentKey: "",
			want:           "stage",
		},
		{
			name:           "explicit environment is not overwritten",
			md:             metadata.New(map[string]string{common.HeaderFliptEnvironment: "stage"}),
			environmentKey: "prod",
			want:           "prod",
		},
		{
			name:           "no header keeps blank snapshot environment",
			md:             metadata.New(nil),
			environmentKey: "",
			want:           "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := metadata.NewIncomingContext(t.Context(), tt.md)
			req := &rpcevaluationv2.EvaluationNamespaceSnapshotRequest{
				Key:            "team-a",
				EnvironmentKey: tt.environmentKey,
			}

			// Reproduce the server chain: the headers interceptor puts the
			// X-Flipt-Environment value on the context, then the evaluation
			// interceptor fills blank request fields from it. Authorization runs
			// after both, but before the handler.
			headers := FliptHeadersUnaryInterceptor(zap.NewNop())
			evaluation := EvaluationUnaryInterceptor()

			var (
				authorized any
				called     bool
			)

			_, err := headers(ctx, req, nil, func(ctx context.Context, req any) (any, error) {
				// authorization sees the request after EvaluationUnaryInterceptor
				// has filled it, so capture what the chain produces.
				_, innerErr := evaluation(ctx, req, nil, func(_ context.Context, req any) (any, error) {
					r, ok := req.(*rpcevaluationv2.EvaluationNamespaceSnapshotRequest)
					require.True(t, ok)
					authorized = r
					called = true
					return nil, nil
				})
				return nil, innerErr
			})
			require.NoError(t, err)
			require.True(t, called)

			r, ok := authorized.(*rpcevaluationv2.EvaluationNamespaceSnapshotRequest)
			require.True(t, ok)
			assert.Equal(t, tt.want, r.EnvironmentKey)

			// authorization derives its input from Request(), so it must
			// see the same environment that the handler serves. A blank key
			// falls back to the default environment, matching the handler's
			// own fallback when no header is present.
			requests := r.Request()
			require.Len(t, requests, 1)
			require.NotNil(t, requests[0].Environment)
			want := tt.want
			if want == "" {
				want = flipt.DefaultEnvironment
			}
			assert.Equal(t, want, *requests[0].Environment)
		})
	}
}

// TestFliptHeadersStreamInterceptor_SnapshotEnvironment covers the streaming
// sibling over raw gRPC, where the request only reaches the wrapper in RecvMsg
// and the environment arrives solely in the X-Flipt-Environment header.
// Authorization reads the message in RecvMsg, so the fill has to happen there.
func TestFliptHeadersStreamInterceptor_SnapshotEnvironment(t *testing.T) {
	tests := []struct {
		name           string
		md             metadata.MD
		environmentKey string
		want           string
	}{
		{
			name:           "header sets blank stream environment",
			md:             metadata.New(map[string]string{common.HeaderFliptEnvironment: "stage"}),
			environmentKey: "",
			want:           "stage",
		},
		{
			name:           "explicit stream environment is not overwritten",
			md:             metadata.New(map[string]string{common.HeaderFliptEnvironment: "stage"}),
			environmentKey: "prod",
			want:           "prod",
		},
		{
			name:           "no header keeps blank stream environment",
			md:             metadata.New(nil),
			environmentKey: "",
			want:           "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := metadata.NewIncomingContext(t.Context(), tt.md)
			source := &rpcevaluationv2.EvaluationNamespaceSnapshotStreamRequest{
				Key:            "team-a",
				EnvironmentKey: tt.environmentKey,
			}

			// The handler reads the request the way the service does: through
			// RecvMsg on the wrapped stream.
			var (
				received   *rpcevaluationv2.EvaluationNamespaceSnapshotStreamRequest
				streamType string
			)
			handler := func(_ any, stream grpc.ServerStream) error {
				streamType = fmt.Sprintf("%T", stream)
				received = &rpcevaluationv2.EvaluationNamespaceSnapshotStreamRequest{}
				return stream.RecvMsg(received)
			}

			err := FliptHeadersStreamInterceptor(zap.NewNop())(nil, &recvStream{ctx: ctx, msg: source}, &grpc.StreamServerInfo{}, handler)
			require.NoError(t, err)
			require.NotNil(t, received)
			assert.Equal(t, tt.want, received.EnvironmentKey)

			// Without a header nothing can be filled, so the stream must not
			// gain the extra wrapper or its RecvMsg indirection.
			if tt.want == "" && tt.environmentKey == "" {
				assert.NotContains(t, streamType, "snapshotStream")
			}

			// authorization derives its input from Request(), so it must see
			// the environment the handler serves
			requests := received.Request()
			require.Len(t, requests, 1)
			require.NotNil(t, requests[0].Environment)
			want := tt.want
			if want == "" {
				want = flipt.DefaultEnvironment
			}
			assert.Equal(t, want, *requests[0].Environment)
		})
	}
}

func TestFliptHeadersStreamInterceptor(t *testing.T) {
	type want struct {
		environment string
		namespace   string
	}

	tests := []struct {
		name string
		md   metadata.MD
		want want
	}{
		{
			name: "no flipt environment",
			want: want{
				environment: flipt.DefaultEnvironment,
				namespace:   flipt.DefaultNamespace,
			},
		},
		{
			name: "flipt environment",
			md:   metadata.New(map[string]string{common.HeaderFliptEnvironment: "foo"}),
			want: want{
				environment: "foo",
				namespace:   flipt.DefaultNamespace,
			},
		},
		{
			name: "no flipt namespace",
			want: want{
				environment: flipt.DefaultEnvironment,
				namespace:   flipt.DefaultNamespace,
			},
		},
		{
			name: "flipt namespace",
			md:   metadata.New(map[string]string{common.HeaderFliptNamespace: "bar"}),
			want: want{
				environment: flipt.DefaultEnvironment,
				namespace:   "bar",
			},
		},
		{
			name: "flipt environment and namespace",
			md:   metadata.New(map[string]string{common.HeaderFliptEnvironment: "foo", common.HeaderFliptNamespace: "bar"}),
			want: want{
				environment: "foo",
				namespace:   "bar",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := t.Context()
			if tt.md != nil {
				ctx = metadata.NewIncomingContext(ctx, tt.md)
			}

			called := false
			handler := func(srv any, stream grpc.ServerStream) error {
				called = true
				environment, _ := cctx.FliptEnvironmentFromContext(stream.Context())
				assert.Equal(t, tt.want.environment, environment)

				namespace, _ := cctx.FliptNamespaceFromContext(stream.Context())
				assert.Equal(t, tt.want.namespace, namespace)
				return nil
			}

			stream := &mockStream{ctx: ctx}
			info := &grpc.StreamServerInfo{}
			logger := zap.NewNop()

			err := FliptHeadersStreamInterceptor(logger)(nil, stream, info, handler)
			require.NoError(t, err)
			assert.True(t, called)
		})
	}
}

func TestEvaluationUnaryInterceptor_Noop(t *testing.T) {
	var (
		req = &flipt.ListFlagRequest{
			NamespaceKey: "foo",
		}

		//nolint:all
		handler = func(ctx context.Context, r any) (any, error) {
			return &flipt.FlagList{
				Flags: []*flipt.Flag{
					{Key: "foo"},
				},
				TotalCount: 1,
			}, nil
		}

		info = &grpc.UnaryServerInfo{
			FullMethod: "FakeMethod",
		}
	)

	got, err := EvaluationUnaryInterceptor()(t.Context(), req, info, handler)
	require.NoError(t, err)

	assert.NotNil(t, got)

	resp, ok := got.(*flipt.FlagList)
	assert.True(t, ok)
	assert.NotNil(t, resp)
	assert.Equal(t, "foo", resp.Flags[0].Key)
}

func TestEvaluationUnaryInterceptor_EnvironmentAndNamespace(t *testing.T) {
	tests := []struct {
		name string
		req  *evaluation.EvaluationRequest
		want *evaluation.EvaluationRequest
	}{
		{
			name: "no environment or namespace",
			req: &evaluation.EvaluationRequest{
				FlagKey: "foo",
			},
			want: &evaluation.EvaluationRequest{
				EnvironmentKey: "test-environment",
				NamespaceKey:   "test-namespace",
				FlagKey:        "foo",
			},
		},
		{
			name: "existing environment and namespace",
			req: &evaluation.EvaluationRequest{
				EnvironmentKey: "foo-environment",
				NamespaceKey:   "foo-namespace",
				FlagKey:        "foo",
			},
			want: &evaluation.EvaluationRequest{
				EnvironmentKey: "foo-environment",
				NamespaceKey:   "foo-namespace",
				FlagKey:        "foo",
			},
		},
		{
			name: "existing environment and no namespace",
			req: &evaluation.EvaluationRequest{
				EnvironmentKey: "foo-environment",
				FlagKey:        "foo",
			},
			want: &evaluation.EvaluationRequest{
				EnvironmentKey: "foo-environment",
				NamespaceKey:   "test-namespace",
				FlagKey:        "foo",
			},
		},
		{
			name: "existing namespace and no environment",
			req: &evaluation.EvaluationRequest{
				NamespaceKey: "foo-namespace",
				FlagKey:      "foo",
			},
			want: &evaluation.EvaluationRequest{
				EnvironmentKey: "test-environment",
				NamespaceKey:   "foo-namespace",
				FlagKey:        "foo",
			},
		},
	}

	for _, tt := range tests {
		ctx := t.Context()
		ctx = cctx.WithFliptEnvironment(ctx, "test-environment")
		ctx = cctx.WithFliptNamespace(ctx, "test-namespace")

		var (
			//nolint:all
			handler = func(_ context.Context, r any) (any, error) {
				// ensure request has ID once it reaches the handler
				req, ok := r.(*evaluation.EvaluationRequest)
				require.True(t, ok)

				assert.Equal(t, tt.want.EnvironmentKey, req.GetEnvironmentKey())
				assert.Equal(t, tt.want.NamespaceKey, req.GetNamespaceKey())

				return &evaluation.EvaluationResponse{}, nil
			}

			info = &grpc.UnaryServerInfo{
				FullMethod: "FakeMethod",
			}
		)

		t.Run(tt.name, func(t *testing.T) {
			_, err := EvaluationUnaryInterceptor()(ctx, tt.req, info, handler)
			require.NoError(t, err)
		})
	}
}

func TestEvaluationUnaryInterceptor_BatchEnvironmentAndNamespace(t *testing.T) {
	ctx := cctx.WithFliptEnvironment(t.Context(), "test-environment")
	ctx = cctx.WithFliptNamespace(ctx, "test-namespace")

	req := &evaluation.BatchEvaluationRequest{
		Requests: []*evaluation.EvaluationRequest{
			{FlagKey: "blank"},
			{EnvironmentKey: "foo-environment", NamespaceKey: "foo-namespace", FlagKey: "set"},
		},
	}

	called := false
	_, err := EvaluationUnaryInterceptor()(ctx, req, &grpc.UnaryServerInfo{FullMethod: "FakeMethod"}, func(_ context.Context, r any) (any, error) {
		called = true
		batch, ok := r.(*evaluation.BatchEvaluationRequest)
		require.True(t, ok)
		require.Len(t, batch.Requests, 2)

		assert.Equal(t, "test-environment", batch.Requests[0].EnvironmentKey)
		assert.Equal(t, "test-namespace", batch.Requests[0].NamespaceKey)
		assert.Equal(t, "foo-environment", batch.Requests[1].EnvironmentKey)
		assert.Equal(t, "foo-namespace", batch.Requests[1].NamespaceKey)

		// authorization derives its input from Request(), so it must see the
		// header environment for the blank item
		requests := batch.Request()
		require.Len(t, requests, 2)
		assert.Equal(t, "test-environment", *requests[0].Environment)
		assert.Equal(t, "foo-environment", *requests[1].Environment)
		return &evaluation.BatchEvaluationResponse{}, nil
	})

	require.NoError(t, err)
	assert.True(t, called)
}

func TestEvaluationUnaryInterceptor_RequestID(t *testing.T) {
	type request interface {
		GetRequestId() string
	}

	type response interface {
		request
		GetTimestamp() *timestamppb.Timestamp
		GetRequestDurationMillis() float64
	}

	for _, test := range []struct {
		name      string
		requestID string
		req       request
		resp      response
	}{
		{
			name:      "Variant evaluation.EvaluationRequest without request ID",
			requestID: "",
			req: &evaluation.EvaluationRequest{
				FlagKey: "foo",
			},
			resp: &evaluation.EvaluationResponse{
				Response: &evaluation.EvaluationResponse_VariantResponse{
					VariantResponse: &evaluation.VariantEvaluationResponse{},
				},
			},
		},
		{
			name:      "Boolean evaluation.EvaluationRequest with request ID",
			requestID: "baz",
			req: &evaluation.EvaluationRequest{
				FlagKey:   "foo",
				RequestId: "baz",
			},
			resp: &evaluation.EvaluationResponse{
				Response: &evaluation.EvaluationResponse_BooleanResponse{
					BooleanResponse: &evaluation.BooleanEvaluationResponse{},
				},
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			var (
				//nolint:all
				handler = func(ctx context.Context, r any) (any, error) {
					// ensure request has ID once it reaches the handler
					req, ok := r.(request)
					require.True(t, ok)

					if test.requestID == "" {
						assert.NotEmpty(t, req.GetRequestId())
						return test.resp, nil
					}

					assert.Equal(t, test.requestID, req.GetRequestId())

					return test.resp, nil
				}

				info = &grpc.UnaryServerInfo{
					FullMethod: "FakeMethod",
				}
			)

			got, err := EvaluationUnaryInterceptor()(t.Context(), test.req, info, handler)
			require.NoError(t, err)

			assert.NotNil(t, got)

			resp, ok := got.(response)
			assert.True(t, ok)
			assert.NotNil(t, resp)

			// check that the requestID is either non-empty
			// or explicitly what was provided for the test
			if test.requestID == "" {
				assert.NotEmpty(t, resp.GetRequestId())
			} else {
				assert.Equal(t, test.requestID, resp.GetRequestId())
			}

			assert.NotZero(t, resp.GetTimestamp())
			assert.NotZero(t, resp.GetRequestDurationMillis())
		})
	}
}

func TestForwardFliptEnvironment(t *testing.T) {
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
	md := ForwardFliptEnvironment(t.Context(), req)
	assert.Empty(t, md.Get(common.HeaderFliptEnvironment))
	req.Header.Add(common.HeaderFliptEnvironment, "extra-environment")

	md = ForwardFliptEnvironment(t.Context(), req)
	assert.Equal(t, []string{"extra-environment"}, md.Get(common.HeaderFliptEnvironment))
}

func TestForwardFliptNamespace(t *testing.T) {
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
	md := ForwardFliptNamespace(t.Context(), req)
	assert.Empty(t, md.Get(common.HeaderFliptNamespace))
	req.Header.Add(common.HeaderFliptNamespace, "extra-namespace")

	md = ForwardFliptNamespace(t.Context(), req)
	assert.Equal(t, []string{"extra-namespace"}, md.Get(common.HeaderFliptNamespace))
}

func TestLoggingSelector(t *testing.T) {
	tests := []struct {
		name       string
		fullMethod string
		want       bool
	}{
		{
			name:       "health check excluded",
			fullMethod: "/grpc.health.v1.Health/Check",
			want:       false,
		},
		{
			name:       "other methods included",
			fullMethod: "/flipt.flipt.v1.FlagService/GetFlag",
			want:       true,
		},
		{
			name:       "evaluation included",
			fullMethod: "/flipt.flipt.v1.EvaluationService/Evaluate",
			want:       true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			callMeta := grpcinterceptors.NewServerCallMeta(tt.fullMethod, &grpc.StreamServerInfo{}, nil)

			got := LoggingSelector(t.Context(), callMeta)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestZapInterceptorLogger(t *testing.T) {
	logger := zap.NewNop()
	ilogger := ZapInterceptorLogger(logger)

	tests := []struct {
		name string
		lvl  grpclogging.Level
	}{
		{
			name: "debug level",
			lvl:  grpclogging.LevelDebug,
		},
		{
			name: "info level",
			lvl:  grpclogging.LevelInfo,
		},
		{
			name: "warn level",
			lvl:  grpclogging.LevelWarn,
		},
		{
			name: "error level",
			lvl:  grpclogging.LevelError,
		},
	}

	ctx := t.Context()
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.NotPanics(t, func() {
				ilogger.Log(ctx, tt.lvl, "test message", "key", "value", "num", 42, "flag", true)
			})
		})
	}

	t.Run("unknown level falls back to info", func(t *testing.T) {
		assert.NotPanics(t, func() {
			ilogger.Log(ctx, grpclogging.Level(99), "test")
		})
	})
}
