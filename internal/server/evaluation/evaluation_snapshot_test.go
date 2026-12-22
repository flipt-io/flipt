package evaluation

import (
	"fmt"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.flipt.io/flipt/internal/config"
	"go.flipt.io/flipt/internal/server/environments"
	"go.flipt.io/flipt/internal/storage"
	storagefs "go.flipt.io/flipt/internal/storage/fs"
	rpcevaluation "go.flipt.io/flipt/rpc/flipt/evaluation"
	"go.uber.org/zap/zaptest"
)

// A segment holding a constraint value that cannot be parsed must be treated as
// not matched, never as if the rule or rollout did not reference it.
func TestEvaluation_SnapshotMalformedConstraint(t *testing.T) {
	const doc = `
namespace: default
flags:
  - key: variant
    name: variant
    type: VARIANT_FLAG_TYPE
    enabled: true
    variants:
      - key: a
    rules:
      - segment:
          keys: [everyone, spenders]
          operator: AND_SEGMENT_OPERATOR
        distributions:
          - variant: a
            rollout: 100
  - key: boolean
    name: boolean
    type: BOOLEAN_FLAG_TYPE
    enabled: false
    rollouts:
      - segment:
          key: spenders
          operator: AND_SEGMENT_OPERATOR
          value: true
segments:
  - key: everyone
    name: everyone
    match_type: ALL_MATCH_TYPE
  - key: spenders
    name: spenders
    match_type: ALL_MATCH_TYPE
    constraints:
      - type: %s
        property: spend
        operator: %s
        value: %q
`

	for _, tt := range []struct {
		name, typ, operator, value string
	}{
		{"number", "NUMBER_COMPARISON_TYPE", "gte", "1,000"},
		{"number set", "NUMBER_COMPARISON_TYPE", "isnotoneof", "1, 2"},
		{"string set", "STRING_COMPARISON_TYPE", "isnotoneof", "a,b"},
		{"datetime", "DATETIME_COMPARISON_TYPE", "gte", "01/02/2026"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var (
				logger = zaptest.NewLogger(t)
				fsys   = fstest.MapFS{
					"default/features.yml": &fstest.MapFile{Data: fmt.Appendf(nil, doc, tt.typ, tt.operator, tt.value)},
				}
			)

			snap, err := storagefs.SnapshotFromFS(logger, storagefs.DefaultFliptConfig(config.TemplatesConfig{}), fsys)
			require.NoError(t, err)

			var (
				env = environments.NewMockEnvironment(t)
				s   = New(logger, NewMockEnvironmentStore(t))
				req = func(key string) *rpcevaluation.EvaluationRequest {
					return &rpcevaluation.EvaluationRequest{
						NamespaceKey: "default",
						FlagKey:      key,
						EntityId:     "entity",
						Context:      map[string]string{"spend": "1"},
					}
				}
			)

			env.On("Key").Return("default").Maybe()

			flag, err := snap.GetFlag(t.Context(), storage.NewResource("default", "variant"))
			require.NoError(t, err)

			variant, err := s.variant(t.Context(), snap, env, flag, req("variant"))
			require.NoError(t, err)
			assert.False(t, variant.Match)

			flag, err = snap.GetFlag(t.Context(), storage.NewResource("default", "boolean"))
			require.NoError(t, err)

			boolean, err := s.boolean(t.Context(), snap, env, flag, req("boolean"))
			require.NoError(t, err)
			assert.False(t, boolean.Enabled)

			// client-side SDKs must also see the segment in the rule and rollout
			ns, err := snap.EvaluationNamespaceSnapshot(t.Context(), "default")
			require.NoError(t, err)

			for _, f := range ns.Flags {
				switch f.Key {
				case "variant":
					assert.Len(t, f.Rules[0].Segments, 2)
				case "boolean":
					assert.Len(t, f.Rollouts[0].GetSegment().Segments, 1)
				}
			}
		})
	}
}

// A malformed constraint must not stop the other constraints of an ANY segment
// from matching.
func TestEvaluation_SnapshotMalformedConstraintAny(t *testing.T) {
	const doc = `
namespace: default
flags:
  - key: boolean
    name: boolean
    type: BOOLEAN_FLAG_TYPE
    enabled: false
    rollouts:
      - segment:
          key: spenders
          value: true
segments:
  - key: spenders
    name: spenders
    match_type: ANY_MATCH_TYPE
    constraints:
      - type: NUMBER_COMPARISON_TYPE
        property: spend
        operator: gte
        value: "1,000"
      - type: STRING_COMPARISON_TYPE
        property: country
        operator: isoneof
        value: '["US"]'
`

	logger := zaptest.NewLogger(t)
	snap, err := storagefs.SnapshotFromFS(logger, storagefs.DefaultFliptConfig(config.TemplatesConfig{}), fstest.MapFS{
		"default/features.yml": &fstest.MapFile{Data: []byte(doc)},
	})
	require.NoError(t, err)

	env := environments.NewMockEnvironment(t)
	env.On("Key").Return("default").Maybe()

	s := New(logger, NewMockEnvironmentStore(t))

	flag, err := snap.GetFlag(t.Context(), storage.NewResource("default", "boolean"))
	require.NoError(t, err)

	for country, want := range map[string]bool{"US": true, "FR": false} {
		res, err := s.boolean(t.Context(), snap, env, flag, &rpcevaluation.EvaluationRequest{
			NamespaceKey: "default",
			FlagKey:      "boolean",
			EntityId:     "entity",
			Context:      map[string]string{"spend": "1", "country": country},
		})
		require.NoError(t, err)
		assert.Equal(t, want, res.Enabled, "country=%s", country)
	}
}
