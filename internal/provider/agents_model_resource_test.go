package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"sync"
	"testing"
	"text/template"
	"time"

	"sync/atomic"

	"github.com/coder/coder/v2/codersdk"
	"github.com/coder/terraform-provider-coderd/integration"
	"github.com/google/uuid"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	providerschema "github.com/hashicorp/terraform-plugin-framework/provider/schema"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	frameworkresource "github.com/hashicorp/terraform-plugin-framework/resource"
	resourceschema "github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-testing/config"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/mod/semver"
)

func TestAgentsModelResolveOrganizationID(t *testing.T) {
	t.Parallel()

	stateOrganizationID := uuid.New()
	planOrganizationID := uuid.New()
	modelID := uuid.New()

	var diags diag.Diagnostics
	got := resolveOrganizationID(UUIDValue(stateOrganizationID), UUIDValue(planOrganizationID), modelID, &diags)
	require.False(t, diags.HasError())
	require.Equal(t, stateOrganizationID, got)

	// Legacy state written before models became organization-scoped lacks
	// organization_id; the configured (planned) value adopts the model.
	diags = nil
	got = resolveOrganizationID(NewUUIDNull(), UUIDValue(planOrganizationID), modelID, &diags)
	require.False(t, diags.HasError())
	require.Equal(t, planOrganizationID, got)

	diags = nil
	resolveOrganizationID(NewUUIDNull(), NewUUIDNull(), modelID, &diags)
	require.True(t, diags.HasError())
	require.Contains(t, diags.Errors()[0].Detail(), modelID.String())
	require.Contains(t, diags.Errors()[0].Detail(), "organization_id")
}

func TestAgentsModelOrganizationRequiresReplace(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name            string
		config, state   types.String
		requiresReplace bool
	}{
		// Adopting an organization into legacy state is an in-place update.
		{"adopt legacy state", types.StringValue(uuid.NewString()), types.StringNull(), false},
		{"change organization", types.StringValue(uuid.NewString()), types.StringValue(uuid.NewString()), true},
		{"unset from config", types.StringNull(), types.StringValue(uuid.NewString()), false},
		{"unknown config", types.StringUnknown(), types.StringValue(uuid.NewString()), true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			resp := &stringplanmodifier.RequiresReplaceIfFuncResponse{}
			agentsModelOrganizationRequiresReplace(t.Context(), planmodifier.StringRequest{
				ConfigValue: tt.config,
				StateValue:  tt.state,
			}, resp)
			require.Equal(t, tt.requiresReplace, resp.RequiresReplace)
		})
	}
}

func TestAgentsModelCreateDiag(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name            string
		probeStatus     int
		probeMessage    string
		wantSummary     string
		wantContains    []string
		wantNotContains []string
	}{
		{
			name:        "supported endpoint identifies invalid organization",
			probeStatus: http.StatusOK,
			wantSummary: "Invalid Agents Model Organization",
			wantContains: []string{
				"target organization not found",
				"may not exist or the token may not have access",
			},
			wantNotContains: []string{agentsModelMinVersion},
		},
		{
			name:         "probe 404 identifies unsupported endpoint",
			probeStatus:  http.StatusNotFound,
			probeMessage: "endpoint not found",
			wantSummary:  "Agents Model Endpoint Unavailable",
			wantContains: []string{
				"target organization not found",
				"endpoint not found",
				agentsModelMinVersion,
			},
		},
		{
			name:         "other probe failure remains generic",
			probeStatus:  http.StatusInternalServerError,
			probeMessage: "probe failed",
			wantSummary:  "Client Error",
			wantContains: []string{
				"target organization not found",
				"probe failed",
				"unable to determine whether the endpoint is supported",
			},
			wantNotContains: []string{agentsModelMinVersion},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			targetOrganizationID := uuid.New()
			defaultOrganizationID := uuid.New()
			targetEndpoint := fmt.Sprintf("/api/v2/organizations/%s/chats/models", targetOrganizationID)
			probeEndpoint := fmt.Sprintf("/api/v2/organizations/%s/chats/models", defaultOrganizationID)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case req.Method == http.MethodPost && req.URL.Path == targetEndpoint:
					w.WriteHeader(http.StatusNotFound)
					require.NoError(t, json.NewEncoder(w).Encode(codersdk.Response{Message: "target organization not found"}))
				case req.Method == http.MethodGet && req.URL.Path == probeEndpoint:
					w.WriteHeader(tt.probeStatus)
					if tt.probeStatus == http.StatusOK {
						require.NoError(t, json.NewEncoder(w).Encode(codersdk.OrganizationChatModelsResponse{}))
						return
					}
					require.NoError(t, json.NewEncoder(w).Encode(codersdk.Response{Message: tt.probeMessage}))
				default:
					http.NotFound(w, req)
				}
			}))
			t.Cleanup(srv.Close)

			srvURL, err := url.Parse(srv.URL)
			require.NoError(t, err)
			r := &AgentsModelResource{data: &CoderdProviderData{
				Client:                codersdk.New(srvURL),
				DefaultOrganizationID: defaultOrganizationID,
			}}

			_, createErr := r.experimentalClient().CreateChatModel(t.Context(), targetOrganizationID, codersdk.CreateChatModelRequest{})
			require.Error(t, createErr)

			diags := r.agentsModelCreateDiag(t.Context(), targetOrganizationID, createErr)
			require.Len(t, diags, 1)
			require.Equal(t, tt.wantSummary, diags[0].Summary())
			for _, want := range append(tt.wantContains, targetOrganizationID.String(), "Original error") {
				require.Contains(t, diags[0].Detail(), want)
			}
			for _, notWant := range tt.wantNotContains {
				require.NotContains(t, diags[0].Detail(), notWant)
			}
		})
	}
}

func TestAgentsModelCreateRequest(t *testing.T) {
	t.Parallel()

	organizationID := uuid.New()
	aiProviderID := uuid.New()
	plan := AgentsModelResourceModel{
		OrganizationID:       UUIDValue(organizationID),
		AIProviderID:         UUIDValue(aiProviderID),
		Model:                types.StringValue("claude-3-5-sonnet-20241022"),
		DisplayName:          types.StringValue("Claude 3.5 Sonnet"),
		Enabled:              types.BoolValue(true),
		ContextLimit:         types.Int64Value(200000),
		CompressionThreshold: types.Int64Value(70),
		ModelConfig:          newAgentsModelConfigValue(`{"max_output_tokens":8192,"temperature":0.7}`),
	}

	var diags diag.Diagnostics
	req := plan.createRequest(&diags)
	require.False(t, diags.HasError(), diags.Errors())
	require.NotNil(t, req.AIProviderID)
	require.Equal(t, aiProviderID, *req.AIProviderID)
	require.Equal(t, "claude-3-5-sonnet-20241022", req.Model)
	require.Equal(t, "Claude 3.5 Sonnet", req.DisplayName)
	require.NotNil(t, req.Enabled)
	require.True(t, *req.Enabled)
	require.NotNil(t, req.ContextLimit)
	require.EqualValues(t, 200000, *req.ContextLimit)
	require.NotNil(t, req.CompressionThreshold)
	require.EqualValues(t, 70, *req.CompressionThreshold)
	require.NotNil(t, req.ModelConfig)
	require.NotNil(t, req.ModelConfig.MaxOutputTokens)
	require.EqualValues(t, 8192, *req.ModelConfig.MaxOutputTokens)
}

func TestAgentsModelUpdateRequestClearsModelConfig(t *testing.T) {
	t.Parallel()

	state := AgentsModelResourceModel{
		OrganizationID:       UUIDValue(uuid.New()),
		AIProviderID:         UUIDValue(uuid.New()),
		Model:                types.StringValue("claude-3-5-sonnet-20241022"),
		DisplayName:          types.StringValue("Claude 3.5 Sonnet"),
		Enabled:              types.BoolValue(true),
		ContextLimit:         types.Int64Value(200000),
		CompressionThreshold: types.Int64Value(70),
		ModelConfig:          newAgentsModelConfigValue(`{"max_output_tokens":8192}`),
	}
	plan := state
	plan.ModelConfig = newAgentsModelConfigNull()

	var diags diag.Diagnostics
	patch := plan.updateRequest(state, &diags)
	require.False(t, diags.HasError(), diags.Errors())
	require.Equal(t, &codersdk.ChatModelCallConfig{}, patch.ModelConfig, "clearing sends an empty object")
	// Unchanged fields are omitted from the patch.
	require.Nil(t, patch.AIProviderID)
	require.Empty(t, patch.Model)
	require.Empty(t, patch.DisplayName)
	require.Nil(t, patch.Enabled)
	require.Nil(t, patch.ContextLimit)
	require.Nil(t, patch.CompressionThreshold)
}

// A changed field appears in the update patch. ModelConfig is covered above;
// this locks the Enabled transition.
func TestAgentsModelUpdateRequestChangedFields(t *testing.T) {
	t.Parallel()

	state := AgentsModelResourceModel{
		OrganizationID:       UUIDValue(uuid.New()),
		AIProviderID:         UUIDValue(uuid.New()),
		Model:                types.StringValue("claude-3-5-sonnet-20241022"),
		DisplayName:          types.StringValue("Claude 3.5 Sonnet"),
		Enabled:              types.BoolValue(true),
		ContextLimit:         types.Int64Value(200000),
		CompressionThreshold: types.Int64Value(70),
		ModelConfig:          newAgentsModelConfigNull(),
	}
	plan := state
	plan.Enabled = types.BoolValue(false)

	var diags diag.Diagnostics
	patch := plan.updateRequest(state, &diags)
	require.False(t, diags.HasError(), diags.Errors())
	require.NotNil(t, patch.Enabled)
	require.False(t, *patch.Enabled, "a changed Enabled is sent")

	// The two compare as equal, but Coder stores them as different configs.
	withoutMax := `{"reasoning_effort":{"default":"medium"}}`
	state.ModelConfig = newAgentsModelConfigValue(`{"reasoning_effort":{"default":"medium","max":"high"}}`)
	plan.ModelConfig = newAgentsModelConfigValue(withoutMax)
	patch = plan.updateRequest(state, &diags)
	require.False(t, diags.HasError(), diags.Errors())
	require.Equal(t, decodeAgentsModelConfigForTest(t, withoutMax), patch.ModelConfig, "a removed max is sent")
}

func TestAgentsModelStateFromModelConfig(t *testing.T) {
	t.Parallel()

	modelConfigID := uuid.New()
	organizationID := uuid.New()
	aiProviderID := uuid.New()
	createdAt := time.Unix(1700000000, 0)
	updatedAt := time.Unix(1700000600, 0)
	// max_output_tokens is MaxInt64 on purpose: it is not exactly representable
	// as a float64, so if the key-sorting step ever decoded numbers into float64
	// (instead of json.Number) it would corrupt this to ...808 and fail the
	// exact-bytes assertion below. This is the numeric-no-regression guard.
	remote := decodeAgentsModelConfigForTest(t, `{"top_p":0.9,"max_output_tokens":9223372036854775807,"top_k":40}`)

	var diags diag.Diagnostics
	acl := agentsACLValue(nil, []uuid.UUID{organizationID})
	state := stateFromModelConfig(codersdk.ChatModel{
		ID:                   modelConfigID,
		OrganizationID:       organizationID,
		AIProviderID:         aiProviderID,
		Model:                "claude-3-5-sonnet-20241022",
		DisplayName:          "Claude 3.5 Sonnet",
		Enabled:              true,
		ContextLimit:         200000,
		CompressionThreshold: 70,
		ModelConfig:          remote,
		CreatedAt:            createdAt,
		UpdatedAt:            updatedAt,
	}, "anthropic", acl, &diags)
	require.False(t, diags.HasError(), diags.Errors())
	require.Equal(t, modelConfigID, state.ID.ValueUUID())
	require.True(t, acl.Equal(state.ACL))
	require.Equal(t, organizationID, state.OrganizationID.ValueUUID())
	require.Equal(t, aiProviderID, state.AIProviderID.ValueUUID())
	require.Equal(t, "anthropic", state.ProviderType.ValueString())
	require.Equal(t, "claude-3-5-sonnet-20241022", state.Model.ValueString())
	require.Equal(t, "Claude 3.5 Sonnet", state.DisplayName.ValueString())
	require.True(t, state.Enabled.ValueBool())
	require.EqualValues(t, 200000, state.ContextLimit.ValueInt64())
	require.EqualValues(t, 70, state.CompressionThreshold.ValueInt64())
	require.Equal(t, createdAt.Unix(), state.CreatedAt.ValueInt64())
	require.Equal(t, updatedAt.Unix(), state.UpdatedAt.ValueInt64())

	// State must store model_config with alphabetically-sorted keys so it
	// byte-matches the user's jsonencode config. The SDK struct order would emit
	// top_p before top_k. Without the byte match, every post-import plan
	// spuriously flips updated_at to "known after apply".
	require.Equal(t,
		`{"max_output_tokens":9223372036854775807,"top_k":40,"top_p":0.9}`,
		state.ModelConfig.ValueString(),
		"state stores model_config with sorted keys and exact number tokens to match jsonencode byte-for-byte")
}

func TestAgentsModelConfigSemanticEquals(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		prior string
		next  string
		equal bool
	}{
		{
			name:  "decimal trailing zeros",
			prior: `{"temperature":0.7}`,
			next:  `{"temperature":0.70}`,
			equal: true,
		},
		{
			name:  "whitespace and key order",
			prior: `{"max_output_tokens":8192,"temperature":0.7}`,
			next:  "{\n  \"temperature\": 0.7,\n  \"max_output_tokens\": 8192\n}",
			equal: true,
		},
		{
			name:  "different values are not equal",
			prior: `{"max_output_tokens":8192}`,
			next:  `{"max_output_tokens":4096}`,
			equal: false,
		},
		{
			name:  "empty objects are equal",
			prior: `{}`,
			next:  "{\n}",
			equal: true,
		},
		{
			name:  "empty object is not equal to a populated config",
			prior: `{}`,
			next:  `{"max_output_tokens":8192}`,
			equal: false,
		},
		{
			name:  "deprecated reasoning_model equals capabilities.reasoning",
			prior: `{"openai_config":{"reasoning_model":true}}`,
			next:  `{"capabilities":{"reasoning":true}}`,
			equal: true,
		},
		{
			name:  "reasoning_model moves without its openai_config siblings",
			prior: `{"openai_config":{"reasoning_model":false,"use_responses_api":true}}`,
			next:  `{"capabilities":{"reasoning":false},"openai_config":{"use_responses_api":true}}`,
			equal: true,
		},
		{
			name:  "capabilities.reasoning wins over reasoning_model",
			prior: `{"capabilities":{"reasoning":false},"openai_config":{"reasoning_model":true}}`,
			next:  `{"capabilities":{"reasoning":false}}`,
			equal: true,
		},
		{
			name:  "reasoning_model dropped by Coder is not equal",
			prior: `{"openai_config":{"reasoning_model":true},"temperature":0.5}`,
			next:  `{"temperature":0.5}`,
			equal: false,
		},
		{
			// Non-object JSON cannot canonicalize through the SDK struct, so the
			// comparison falls back to jsontypes' JSON-level semantic equality.
			name:  "non-object json falls back to json equality",
			prior: `[1, 2]`,
			next:  `[1,2]`,
			equal: true,
		},
		// From here, next is what Coder returns since coder/coder#33762 for a
		// stored prior, unless the name says otherwise.
		{
			name:  "max moved, model accepts no level above it",
			prior: `{"reasoning_effort":{"default":"medium","max":"high"}}`,
			next:  `{"reasoning_effort":{"default":"medium"}}`,
			equal: true,
		},
		{
			name:  "max moved to the levels of the model at or below it",
			prior: `{"reasoning_effort":{"default":"medium","max":"high"}}`,
			next:  `{"reasoning_effort":{"default":"medium"},"capabilities":{"reasoning_efforts":["none","low","medium","high"]}}`,
			equal: true,
		},
		{
			name:  "max below every level of the model keeps the lowest",
			prior: `{"reasoning_effort":{"default":"minimal","max":"minimal"}}`,
			next:  `{"reasoning_effort":{"default":"minimal"},"capabilities":{"reasoning_efforts":["low"]}}`,
			equal: true,
		},
		{
			name:  "max without a default leaves no reasoning_effort",
			prior: `{"reasoning_effort":{"max":"high"},"temperature":0.5}`,
			next:  `{"temperature":0.5}`,
			equal: true,
		},
		{
			name:  "list changed in Coder to hold a level above the max",
			prior: `{"reasoning_effort":{"default":"medium","max":"high"}}`,
			next:  `{"reasoning_effort":{"default":"medium"},"capabilities":{"reasoning_efforts":["low","medium","high","xhigh"]}}`,
			equal: false,
		},
		{
			name:  "list set in Coder, which a max never returns out of order",
			prior: `{"reasoning_effort":{"default":"medium","max":"high"}}`,
			next:  `{"reasoning_effort":{"default":"medium"},"capabilities":{"reasoning_efforts":["medium","low"]}}`,
			equal: false,
		},
		{
			name:  "list set in Coder next to the highest max, which cuts no model",
			prior: `{"reasoning_effort":{"default":"high","max":"max"}}`,
			next:  `{"reasoning_effort":{"default":"high"},"capabilities":{"reasoning_efforts":["low","medium","high"]}}`,
			equal: false,
		},
		{
			name:  "list set in Coder to the highest level, which no cut leaves",
			prior: `{"reasoning_effort":{"default":"medium","max":"high"}}`,
			next:  `{"reasoning_effort":{"default":"medium"},"capabilities":{"reasoning_efforts":["max"]}}`,
			equal: false,
		},
		{
			name:  "default changed in Coder next to a moved max",
			prior: `{"reasoning_effort":{"default":"medium","max":"high"}}`,
			next:  `{"reasoning_effort":{"default":"low"},"capabilities":{"reasoning_efforts":["none","low","medium","high"]}}`,
			equal: false,
		},
		{
			name:  "max cuts the list, which Coder returns in scale order without repeats",
			prior: `{"reasoning_effort":{"default":"medium","max":"high"},"capabilities":{"reasoning_efforts":["high","low","low","xhigh"]}}`,
			next:  `{"reasoning_effort":{"default":"medium"},"capabilities":{"reasoning_efforts":["low","high"]}}`,
			equal: true,
		},
		{
			name:  "max cuts nothing, so Coder returns the list as stored",
			prior: `{"reasoning_effort":{"default":"medium","max":"high"},"capabilities":{"reasoning_efforts":["medium","low"]}}`,
			next:  `{"reasoning_effort":{"default":"medium"},"capabilities":{"reasoning_efforts":["medium","low"]}}`,
			equal: true,
		},
		{
			name:  "max below every listed level keeps the lowest",
			prior: `{"reasoning_effort":{"default":"low","max":"low"},"capabilities":{"reasoning_efforts":["xhigh","high"]}}`,
			next:  `{"reasoning_effort":{"default":"low"},"capabilities":{"reasoning_efforts":["high"]}}`,
			equal: true,
		},
		{
			name:  "list changed in Coder next to a max that cuts it",
			prior: `{"reasoning_effort":{"default":"medium","max":"high"},"capabilities":{"reasoning_efforts":["low","medium","high","xhigh"]}}`,
			next:  `{"reasoning_effort":{"default":"medium"},"capabilities":{"reasoning_efforts":["low","medium"]}}`,
			equal: false,
		},
		{
			// Coder v2.40 and main return the max as stored.
			name:  "max changed in Coder, returned as stored",
			prior: `{"reasoning_effort":{"default":"medium","max":"high"}}`,
			next:  `{"reasoning_effort":{"default":"medium","max":"xhigh"}}`,
			equal: false,
		},
		{
			name:  "max changed in Coder next to a list that neither max cuts, returned as stored",
			prior: `{"reasoning_effort":{"default":"medium","max":"high"},"capabilities":{"reasoning_efforts":["low","medium"]}}`,
			next:  `{"reasoning_effort":{"default":"medium","max":"xhigh"},"capabilities":{"reasoning_efforts":["low","medium"]}}`,
			equal: false,
		},
		{
			name:  "list dropped by Coder v2.40, max returned as stored",
			prior: `{"reasoning_effort":{"default":"medium","max":"high"},"capabilities":{"reasoning_efforts":["low","medium"]}}`,
			next:  `{"reasoning_effort":{"default":"medium","max":"high"}}`,
			equal: false,
		},
		{
			name:  "empty list is no list",
			prior: `{"capabilities":{"reasoning_efforts":[]},"temperature":0.5}`,
			next:  `{"temperature":0.5}`,
			equal: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			prior, next := newAgentsModelConfigValue(tc.prior), newAgentsModelConfigValue(tc.next)
			equal, diags := prior.StringSemanticEquals(t.Context(), next)
			require.False(t, diags.HasError(), diags.Errors())
			require.Equal(t, tc.equal, equal)
			// Read compares a refresh with prior state, where either side can
			// be the older spelling.
			equal, diags = next.StringSemanticEquals(t.Context(), prior)
			require.False(t, diags.HasError(), diags.Errors())
			require.Equal(t, tc.equal, equal, "with the documents swapped")
		})
	}
}

func TestAgentsModelConfigCanonicalJSON(t *testing.T) {
	t.Parallel()

	t.Run("empty object canonicalizes to empty object", func(t *testing.T) {
		t.Parallel()
		got, err := agentsModelConfigCanonicalJSON(`{}`)
		require.NoError(t, err)
		require.Equal(t, `{}`, got)
	})

	t.Run("keys are ordered deterministically", func(t *testing.T) {
		t.Parallel()
		// The equality approach relies on json.Marshal emitting struct fields in a
		// stable order, so lock that invariant: regardless of input ordering the
		// canonical form follows the ChatModelCallConfig field declaration order.
		got, err := agentsModelConfigCanonicalJSON(`{"temperature":0.7,"max_output_tokens":8192}`)
		require.NoError(t, err)
		require.Equal(t, `{"max_output_tokens":8192,"temperature":0.7}`, got)
	})

	t.Run("empty reasoning_efforts list is omitted", func(t *testing.T) {
		t.Parallel()
		// The not-empty validator relies on this: Coder returns null for a
		// model_config that holds nothing but an empty list.
		got, err := agentsModelConfigCanonicalJSON(`{"capabilities":{"reasoning_efforts":[]}}`)
		require.NoError(t, err)
		require.Equal(t, `{}`, got)
	})

	t.Run("invalid json returns an error", func(t *testing.T) {
		t.Parallel()
		_, err := agentsModelConfigCanonicalJSON(`{`)
		require.Error(t, err)
	})

	t.Run("non-object json returns an error", func(t *testing.T) {
		t.Parallel()
		// A JSON array is valid JSON but cannot decode into the SDK struct; this is
		// the case that exercises the StringSemanticEquals fallback path.
		_, err := agentsModelConfigCanonicalJSON(`[1, 2]`)
		require.Error(t, err)
	})
}

func TestAgentsModelDecodeConfig(t *testing.T) {
	t.Parallel()

	t.Run("null is omitted", func(t *testing.T) {
		t.Parallel()
		var diags diag.Diagnostics
		require.Nil(t, agentsModelDecodeConfig(newAgentsModelConfigNull(), &diags))
		require.False(t, diags.HasError(), diags.Errors())
	})

	t.Run("valid json decodes", func(t *testing.T) {
		t.Parallel()
		var diags diag.Diagnostics
		got := agentsModelDecodeConfig(newAgentsModelConfigValue(`{"max_output_tokens":8192}`), &diags)
		require.False(t, diags.HasError(), diags.Errors())
		require.NotNil(t, got)
		require.NotNil(t, got.MaxOutputTokens)
		require.EqualValues(t, 8192, *got.MaxOutputTokens)
	})

	t.Run("invalid json reports a diagnostic", func(t *testing.T) {
		t.Parallel()
		var diags diag.Diagnostics
		require.Nil(t, agentsModelDecodeConfig(newAgentsModelConfigValue(`{`), &diags))
		require.True(t, diags.HasError())
	})
}

// The stored values are what Coder v2.40.1 and main return for each config.
func TestAgentsModelCheckReasoningDropped(t *testing.T) {
	t.Parallel()

	const (
		newKeyDropped = "capabilities.reasoning not supported by this Coder deployment"
		oldKeyDropped = "openai_config.reasoning_model not stored by this Coder deployment"
	)
	for name, tc := range map[string]struct {
		planned     string
		stored      string
		wantSummary string
	}{
		"new key dropped by v2.40":                 {planned: `{"capabilities":{"reasoning":true},"temperature":0.7}`, stored: `{"temperature":0.7}`, wantSummary: newKeyDropped},
		"new key dropped with nothing left":        {planned: `{"capabilities":{"reasoning":true}}`, wantSummary: newKeyDropped},
		"new key stored by main":                   {planned: `{"capabilities":{"reasoning":true}}`, stored: `{"capabilities":{"reasoning":true}}`},
		"old key stored by v2.40":                  {planned: `{"openai_config":{"reasoning_model":true}}`, stored: `{"openai_config":{"reasoning_model":true}}`},
		"old key moved by main":                    {planned: `{"openai_config":{"reasoning_model":false}}`, stored: `{"capabilities":{"reasoning":false}}`},
		"old key dropped by main":                  {planned: `{"openai_config":{"reasoning_model":true},"temperature":0.7}`, stored: `{"temperature":0.7}`, wantSummary: oldKeyDropped},
		"both keys, v2.40 stores the old one":      {planned: `{"capabilities":{"reasoning":true},"openai_config":{"reasoning_model":true}}`, stored: `{"openai_config":{"reasoning_model":true}}`},
		"keys differ, v2.40 stores the old one":    {planned: `{"capabilities":{"reasoning":false},"openai_config":{"reasoning_model":true}}`, stored: `{"openai_config":{"reasoning_model":true}}`, wantSummary: newKeyDropped},
		"model_config without a reasoning setting": {planned: `{"temperature":0.7}`, stored: `{"temperature":0.7}`},
		"no model_config":                          {},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			plan := AgentsModelResourceModel{ModelConfig: newAgentsModelConfigNull()}
			if tc.planned != "" {
				plan.ModelConfig = newAgentsModelConfigValue(tc.planned)
			}
			var model codersdk.ChatModel
			if tc.stored != "" {
				model.ModelConfig = decodeAgentsModelConfigForTest(t, tc.stored)
			}

			var diags diag.Diagnostics
			checkReasoningDropped(plan, model, &diags)
			if tc.wantSummary == "" {
				require.False(t, diags.HasError(), diags.Errors())
				return
			}
			require.Len(t, diags.Errors(), 1)
			require.Equal(t, tc.wantSummary, diags.Errors()[0].Summary())
		})
	}
}

func TestAgentsModelConfigNotEmptyValidator(t *testing.T) {
	t.Parallel()

	v := agentsModelConfigNotEmptyValidator{}
	validate := func(t *testing.T, config types.String) diag.Diagnostics {
		resp := &validator.StringResponse{}
		v.ValidateString(t.Context(), validator.StringRequest{
			Path:        path.Root("model_config"),
			ConfigValue: config,
		}, resp)
		return resp.Diagnostics
	}

	t.Run("empty object is rejected", func(t *testing.T) {
		t.Parallel()
		require.True(t, validate(t, types.StringValue(`{}`)).HasError())
	})

	t.Run("empty object with whitespace is rejected", func(t *testing.T) {
		t.Parallel()
		require.True(t, validate(t, types.StringValue("{\n  \n}")).HasError())
	})

	t.Run("populated config is allowed", func(t *testing.T) {
		t.Parallel()
		require.False(t, validate(t, types.StringValue(`{"max_output_tokens":8192}`)).HasError())
	})

	t.Run("null is allowed", func(t *testing.T) {
		t.Parallel()
		require.False(t, validate(t, types.StringNull()).HasError())
	})

	t.Run("unknown is allowed", func(t *testing.T) {
		t.Parallel()
		require.False(t, validate(t, types.StringUnknown()).HasError())
	})

	t.Run("invalid json is left for the custom type to report", func(t *testing.T) {
		t.Parallel()
		require.False(t, validate(t, types.StringValue(`{`)).HasError())
	})

	t.Run("non-object json is rejected", func(t *testing.T) {
		t.Parallel()
		require.True(t, validate(t, types.StringValue(`[1,2]`)).HasError())
	})
}

func TestAgentsModelConfigNoDroppedKeysValidator(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		config  types.String
		wantErr string
	}{
		{name: "recognized config", config: types.StringValue(`{"max_output_tokens":8192,"temperature":0.7}`)},
		{name: "unknown nested field", config: types.StringValue(`{"provider_options":{"anthropic":{"bogus_setting":"x"}}}`), wantErr: "bogus_setting"},
		{name: "null", config: types.StringNull()},
		{name: "unknown", config: types.StringUnknown()},
		// Invalid and non-object JSON are other validators' problem.
		{name: "invalid json", config: types.StringValue(`{`)},
		{name: "non-object json", config: types.StringValue(`[1,2]`)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			resp := &validator.StringResponse{}
			agentsModelConfigNoDroppedKeysValidator{}.ValidateString(t.Context(), validator.StringRequest{
				Path:        path.Root("model_config"),
				ConfigValue: tt.config,
			}, resp)
			if tt.wantErr == "" {
				require.False(t, resp.Diagnostics.HasError())
				return
			}
			require.True(t, resp.Diagnostics.HasError())
			require.Contains(t, resp.Diagnostics[0].Detail(), tt.wantErr)
		})
	}
}

func TestAgentsModelResourceValidationDefersUnknownConfig(t *testing.T) {
	t.Parallel()

	// PlanOnly reaches provider Configure(), which fetches the current user
	// and entitlements, so use a mock server instead of an unreachable URL.
	srv := newMockServer(nil)
	defer srv.Close()

	cfg := `provider "coderd" {
  url   = "` + srv.URL + `"
  token = "test-token"
}

variable "ai_provider_id" {
  type = string
}

resource "coderd_agents_model" "sonnet" {
  ai_provider_id = var.ai_provider_id
  model          = "claude-3-5-sonnet-20241022"
  context_limit  = 200000
}
`
	resource.Test(t, resource.TestCase{
		IsUnitTest:               true,
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				// ai_provider_id is unknown during the validate walk even though
				// ConfigVariables supplies a concrete plan value.
				Config: cfg,
				ConfigVariables: config.Variables{
					"ai_provider_id": config.StringVariable(uuid.NewString()),
				},
				PlanOnly:           true,
				ExpectNonEmptyPlan: true,
			},
			{
				Config: `provider "coderd" {
  url   = "` + srv.URL + `"
  token = "test-token"
}

resource "terraform_data" "group" {
  input = "` + uuid.NewString() + `"
}

resource "coderd_agents_model" "sonnet" {
  ai_provider_id = "` + uuid.NewString() + `"
  model          = "claude-3-5-sonnet-20241022"
  context_limit  = 200000
  acl = {
    users  = []
    groups = [terraform_data.group.output]
  }
}
`,
				PlanOnly:           true,
				ExpectNonEmptyPlan: true,
			},
		},
	})
}

func TestAgentsModelResourceACLRequiresBothLists(t *testing.T) {
	t.Parallel()

	resource.Test(t, resource.TestCase{
		IsUnitTest:               true,
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: `provider "coderd" {
  url   = "https://coder.example.com"
  token = "test-token"
}

resource "coderd_agents_model" "sonnet" {
  ai_provider_id = "` + uuid.NewString() + `"
  model          = "claude-3-5-sonnet-20241022"
  context_limit  = 200000
  acl = {
    groups = []
  }
}
`,
				ExpectError: regexp.MustCompile(`acl\.users`),
			},
		},
	})
}

func TestAgentsModelResourcePlanDefersUnknownOrganizationID(t *testing.T) {
	t.Parallel()

	// PlanOnly reaches provider Configure(), which fetches the current user
	// and entitlements, so use a mock server instead of an unreachable URL.
	srv := newMockServer(nil)
	defer srv.Close()

	cfg := `provider "coderd" {
  url   = "` + srv.URL + `"
  token = "test-token"
}

variable "organization_id" {
  type = string
}

resource "terraform_data" "organization" {
  input = var.organization_id
}

resource "coderd_agents_model" "sonnet" {
  organization_id = terraform_data.organization.output
  ai_provider_id   = "` + uuid.NewString() + `"
  model            = "claude-3-5-sonnet-20241022"
  context_limit    = 200000
}
`
	resource.Test(t, resource.TestCase{
		IsUnitTest:               true,
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				// terraform_data.output remains unknown in the initial plan even
				// though ConfigVariables supplies a concrete input value.
				Config: cfg,
				ConfigVariables: config.Variables{
					"organization_id": config.StringVariable(uuid.NewString()),
				},
				PlanOnly:           true,
				ExpectNonEmptyPlan: true,
			},
		},
	})
}

func TestAccAgentsModelResource(t *testing.T) {
	t.Parallel()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("Acceptance tests are disabled.")
	}
	ctx := t.Context()
	client := integration.StartCoder(ctx, t, "agents_model_acc", integration.UseLicense)
	skipUnlessAgentsModelEndpoint(ctx, t, client)
	organization, err := client.CreateOrganization(ctx, codersdk.CreateOrganizationRequest{
		Name:        "agents-model-acc",
		DisplayName: "Agents Model Acceptance",
	})
	require.NoError(t, err, "create non-default organization")
	t.Cleanup(func() { _ = client.DeleteOrganization(context.WithoutCancel(t.Context()), organization.ID.String()) })
	aiProvider := createAccAgentsModelAIProvider(ctx, t, client)

	cfg1 := testAccAgentsModelResourceConfig{
		URL:                  client.URL.String(),
		Token:                client.SessionToken(),
		OrganizationID:       organization.ID.String(),
		AIProviderID:         aiProvider.ID.String(),
		Model:                "claude-3-5-sonnet-20241022",
		DisplayName:          "Claude 3.5 Sonnet",
		ContextLimit:         200000,
		CompressionThreshold: 70,
		MaxOutputTokens:      8192,
		Temperature:          "0.7",
	}
	cfg2 := cfg1
	cfg2.DisplayName = "Claude 3.5 Sonnet Updated"
	cfg2.ContextLimit = 180000
	cfg2.CompressionThreshold = 60
	cfg2.MaxOutputTokens = 4096
	cfg2.Temperature = "0.2"
	droppedReasoning, droppedReasoningError := accAgentsModelDroppedReasoning(ctx, t, client, aiProvider.ID)
	cfg1Dropped, cfg2Dropped := cfg1, cfg2
	cfg1Dropped.Reasoning, cfg2Dropped.Reasoning = droppedReasoning, droppedReasoning

	// Captured from the applied state so the import step can compare model_config semantically.
	var priorModelConfig string

	resource.Test(t, resource.TestCase{
		IsUnitTest:               true,
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config:      cfg1Dropped.String(t),
				ExpectError: droppedReasoningError,
			},
			{
				Config: cfg1.String(t),
				// The failed create left the model in state, tainted.
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction("coderd_agents_model.sonnet", plancheck.ResourceActionReplace),
					},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrSet("coderd_agents_model.sonnet", "id"),
					resource.TestCheckResourceAttr("coderd_agents_model.sonnet", "organization_id", organization.ID.String()),
					resource.TestCheckResourceAttr("coderd_agents_model.sonnet", "ai_provider_id", aiProvider.ID.String()),
					resource.TestCheckResourceAttr("coderd_agents_model.sonnet", "provider_type", "anthropic"),
					resource.TestCheckResourceAttr("coderd_agents_model.sonnet", "model", cfg1.Model),
					resource.TestCheckResourceAttr("coderd_agents_model.sonnet", "display_name", cfg1.DisplayName),
					resource.TestCheckResourceAttr("coderd_agents_model.sonnet", "enabled", "true"),
					resource.TestCheckResourceAttr("coderd_agents_model.sonnet", "context_limit", "200000"),
					resource.TestCheckResourceAttr("coderd_agents_model.sonnet", "compression_threshold", "70"),
					testCheckAgentsModelConfig(8192, 0.7),
					resource.TestCheckResourceAttrWith("coderd_agents_model.sonnet", "model_config", func(value string) error {
						priorModelConfig = value
						return nil
					}),
				),
			},
			{
				ResourceName:      "coderd_agents_model.sonnet",
				ImportState:       true,
				ImportStateVerify: true,
				ImportStateIdFunc: func(s *terraform.State) (string, error) {
					rs, ok := s.RootModule().Resources["coderd_agents_model.sonnet"]
					if !ok {
						return "", fmt.Errorf("coderd_agents_model.sonnet not found in state")
					}
					return rs.Primary.Attributes["organization_id"] + "/" + rs.Primary.ID, nil
				},
				// Coder serializes model_config fields in struct order while jsonencode sorts them
				// alphabetically, so ImportStateVerify's byte comparison can't match it. Compare it
				// semantically via ImportStateCheck instead.
				ImportStateVerifyIgnore: []string{"model_config"},
				ImportStateCheck:        importStateCheckModelConfigEquivalent(&priorModelConfig),
			},
			{
				Config: cfg2.String(t),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("coderd_agents_model.sonnet", "display_name", cfg2.DisplayName),
					resource.TestCheckResourceAttr("coderd_agents_model.sonnet", "context_limit", "180000"),
					resource.TestCheckResourceAttr("coderd_agents_model.sonnet", "compression_threshold", "60"),
					testCheckAgentsModelConfig(4096, 0.2),
				),
			},
			{
				Config:   cfg2.String(t),
				PlanOnly: true,
			},
			{
				Config:      cfg2Dropped.String(t),
				ExpectError: droppedReasoningError,
			},
		},
	})
}

// accAgentsModelDroppedReasoning returns the reasoning setting that the
// deployment drops from a Claude model, and the error an apply of it must
// report. Coder v2.40 and older do not know capabilities.reasoning. Coder main
// stores it and drops openai_config.reasoning_model, but reports the version
// of the last release, so this asks the deployment.
func accAgentsModelDroppedReasoning(ctx context.Context, t *testing.T, client *codersdk.Client, aiProviderID uuid.UUID) (string, *regexp.Regexp) {
	t.Helper()
	organizationID := accDefaultOrganizationID(ctx, t, client)
	exp := codersdk.NewExperimentalClient(client)
	probe, err := exp.CreateChatModel(ctx, organizationID, codersdk.CreateChatModelRequest{
		AIProviderID: &aiProviderID,
		Model:        "claude-reasoning-probe",
		ContextLimit: new(int64(200000)),
		ModelConfig:  &codersdk.ChatModelCallConfig{Capabilities: codersdk.ChatModelCapabilities{Reasoning: new(true)}},
	})
	require.NoError(t, err, "create the probe model")
	require.NoError(t, exp.DeleteChatModel(ctx, organizationID, probe.ID), "delete the probe model")
	if probe.ModelConfig == nil || probe.ModelConfig.Capabilities.Reasoning == nil {
		return "capabilities = { reasoning = true }", regexp.MustCompile(`capabilities\.reasoning not supported by this Coder deployment`)
	}
	return "openai_config = { reasoning_model = true }", regexp.MustCompile(`openai_config\.reasoning_model not stored by this Coder deployment`)
}

// TestAccAgentsModelResourceModelConfigNoDrift proves the custom type prevents a
// perpetual diff when Coder re-serializes a decimal value, returns
// openai_config.reasoning_model as capabilities.reasoning, or returns
// reasoning_effort.max as capabilities.reasoning_efforts.
func TestAccAgentsModelResourceModelConfigNoDrift(t *testing.T) {
	t.Parallel()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("Acceptance tests are disabled.")
	}
	ctx := t.Context()
	client := integration.StartCoder(ctx, t, "agents_model_drift_acc", integration.UseLicense)
	skipUnlessAgentsModelEndpoint(ctx, t, client)
	aiProvider := createAccAgentsModelOpenAIProvider(ctx, t, client)
	buildInfo, err := client.BuildInfo(ctx)
	require.NoError(t, err, "fetch buildinfo")
	reasoning := ""
	// Coder v2.37 has no openai_config.reasoning_model and drops it.
	if semver.Compare(buildInfo.CanonicalVersion(), "v"+agentsModelReasoningModelMinVersion) >= 0 {
		reasoning = "openai_config = { reasoning_model = true }"
	}

	cfg := fmt.Sprintf(`
provider "coderd" {
  url   = %q
  token = %q
}

resource "coderd_agents_model" "gpt" {
  ai_provider_id = %q
  model          = "gpt-5"
  context_limit  = 200000

  model_config = jsonencode({
    temperature      = 0.70
    reasoning_effort = { default = "medium", max = "high" }
    %s
  })
}
`, client.URL.String(), client.SessionToken(), aiProvider.ID.String(), reasoning)

	resource.Test(t, resource.TestCase{
		IsUnitTest:               true,
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: cfg,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrSet("coderd_agents_model.gpt", "id"),
				),
			},
			{
				// Re-planning the identical config must yield an empty plan: this is
				// the live proof that no re-encoding causes drift.
				Config:   cfg,
				PlanOnly: true,
			},
		},
	})
}

// TestAccAgentsModelResourceImportNoDrift proves that importing a model and
// re-planning the identical config is a clean, empty plan, and that a config
// which differs from state only in encoding converges after one apply.
//
// The model is created out-of-band (so import, not a prior apply, is what seeds
// state) and then imported. Read stores model_config as alphabetically-sorted
// JSON (agentsModelConfigToState), which byte-matches the HCL config's jsonencode
// output. top_p/top_k are chosen because the SDK struct order (top_p, top_k)
// differs from jsonencode's alphabetical order (top_k, top_p): if state were
// stored in struct order, the byte mismatch would make the first plan after
// import an update. Sorting keys in state removes the mismatch, so the re-plan
// is empty.
func TestAccAgentsModelResourceImportNoDrift(t *testing.T) {
	t.Parallel()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("Acceptance tests are disabled.")
	}
	ctx := t.Context()
	client := integration.StartCoder(ctx, t, "agents_model_import_acc", integration.UseLicense)
	skipUnlessAgentsModelEndpoint(ctx, t, client)
	aiProvider := createAccAgentsModelAIProvider(ctx, t, client)

	// Create the model out-of-band so state is first populated by import (Read).
	organization := accDefaultOrganization(ctx, t, client)
	organizationID := organization.ID
	exp := codersdk.NewExperimentalClient(client)
	created, err := exp.CreateChatModel(ctx, organizationID, codersdk.CreateChatModelRequest{
		AIProviderID: &aiProvider.ID,
		Model:        "claude-3-5-sonnet-20241022",
		ContextLimit: new(int64(200000)),
		ModelConfig: &codersdk.ChatModelCallConfig{
			TopP: new(0.9),
			TopK: new(int64(40)),
			ReasoningEffort: &codersdk.ChatModelReasoningEffortConfig{
				Default: new(codersdk.ChatModelReasoningEffortMedium),
				Max:     new(codersdk.ChatModelReasoningEffortHigh),
			},
		},
	})
	require.NoError(t, err, "create chat model config out-of-band")
	// WithoutCancel: t.Context() is already cancelled by the time cleanup runs.
	t.Cleanup(func() { _ = exp.DeleteChatModel(context.WithoutCancel(t.Context()), organizationID, created.ID) })
	// Coder returns reasoning_effort.max as stored until coder/coder#33762.
	// After it no response has a max, so the config's max plans one update.
	afterImport := plancheck.ResourceActionNoop
	if created.ModelConfig.ReasoningEffort.Max == nil {
		afterImport = plancheck.ResourceActionUpdate
	}

	cfgWith := func(modelConfig string) string {
		return fmt.Sprintf(`
provider "coderd" {
  url   = %q
  token = %q
}

resource "coderd_agents_model" "sonnet" {
  ai_provider_id = %q
  model          = "claude-3-5-sonnet-20241022"
  context_limit  = 200000

  model_config = %s
}
`, client.URL.String(), client.SessionToken(), aiProvider.ID.String(), modelConfig)
	}
	cfg := cfgWith(`jsonencode({ top_p = 0.9, top_k = 40, reasoning_effort = { default = "medium", max = "high" } })`)

	resource.Test(t, resource.TestCase{
		IsUnitTest:               true,
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				// Import seeds state with the sorted model_config JSON.
				Config:             cfg,
				ResourceName:       "coderd_agents_model.sonnet",
				ImportState:        true,
				ImportStateId:      organization.Name + "/" + created.ID.String(),
				ImportStatePersist: true,
			},
			{
				// Re-plan against the same config must be a clean no-op: the sorted
				// model_config in state byte-matches the jsonencode config, so it
				// does not drift and updated_at is not flipped to "known after
				// apply". Where Coder returns no max, the plan is the one update
				// that sends it. The harness fails this step unless the plan
				// after the apply is empty.
				Config: cfg,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction("coderd_agents_model.sonnet", afterImport),
					},
				},
			},
			{
				// The same settings in another encoding plan one update. The
				// harness fails this step unless the plan after that apply is
				// empty.
				Config: cfgWith(`"{\"top_p\": 0.9, \"top_k\": 40, \"reasoning_effort\": {\"default\": \"medium\", \"max\": \"high\"}}"`),
			},
		},
	})
}

// TestAccAgentsModelResourceEmptyModelConfig locks in the empty-config guard: an
// empty "{}" is rejected at plan time rather than tripping a post-apply error.
func TestAccAgentsModelResourceEmptyModelConfig(t *testing.T) {
	t.Parallel()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("Acceptance tests are disabled.")
	}
	ctx := t.Context()
	client := integration.StartCoder(ctx, t, "agents_model_empty_acc", integration.UseLicense)
	skipUnlessAgentsModelEndpoint(ctx, t, client)
	aiProvider := createAccAgentsModelAIProvider(ctx, t, client)

	cfg := fmt.Sprintf(`
provider "coderd" {
  url   = %q
  token = %q
}

resource "coderd_agents_model" "sonnet" {
  ai_provider_id = %q
  model          = "claude-3-5-sonnet-20241022"
  context_limit  = 200000

  model_config = jsonencode({})
}
`, client.URL.String(), client.SessionToken(), aiProvider.ID.String())

	resource.Test(t, resource.TestCase{
		IsUnitTest:               true,
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config:      cfg,
				ExpectError: regexp.MustCompile(`Empty model_config`),
			},
		},
	})
}

type testAccAgentsModelResourceConfig struct {
	URL                  string
	Token                string
	OrganizationID       string
	AIProviderID         string
	Model                string
	DisplayName          string
	ContextLimit         int
	CompressionThreshold int
	MaxOutputTokens      int
	Temperature          string
	Reasoning            string
}

func (c testAccAgentsModelResourceConfig) String(t *testing.T) string {
	t.Helper()
	const tpl = `
provider "coderd" {
  url   = "{{.URL}}"
  token = "{{.Token}}"
}

resource "coderd_agents_model" "sonnet" {
{{- if .OrganizationID }}
  organization_id       = "{{.OrganizationID}}"
{{- end }}
  ai_provider_id         = "{{.AIProviderID}}"
  model                  = "{{.Model}}"
  display_name           = "{{.DisplayName}}"
  enabled                = true
  context_limit          = {{.ContextLimit}}
  compression_threshold  = {{.CompressionThreshold}}

  model_config = jsonencode({
    max_output_tokens = {{.MaxOutputTokens}}
    temperature       = {{.Temperature}}
    {{.Reasoning}}
  })
}
`
	var out bytes.Buffer
	require.NoError(t, template.Must(template.New("agentsModelResource").Parse(tpl)).Execute(&out, c))
	return out.String()
}

// TestAccAgentsModelResourceProviderTypeRederive covers the provider_type plan
// modifier (useStateForUnknownUnlessChanged on ai_provider_id): provider_type
// stays known in the plan while ai_provider_id is unchanged, and recomputes when
// ai_provider_id points at a provider of a different type.
func TestAccAgentsModelResourceProviderTypeRederive(t *testing.T) {
	t.Parallel()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("Acceptance tests are disabled.")
	}
	ctx := t.Context()
	client := integration.StartCoder(ctx, t, "agents_model_provider_type_acc", integration.UseLicense)
	skipUnlessAgentsModelEndpoint(ctx, t, client)
	anthropic := createAccAgentsModelAIProvider(ctx, t, client)
	openai := createAccAgentsModelOpenAIProvider(ctx, t, client)

	cfg := func(providerID string, contextLimit int) string {
		return fmt.Sprintf(`
provider "coderd" {
  url   = %q
  token = %q
}

resource "coderd_agents_model" "sonnet" {
  ai_provider_id = %q
  model          = "claude-3-5-sonnet-20241022"
  context_limit  = %d
}
`, client.URL.String(), client.SessionToken(), providerID, contextLimit)
	}

	resource.Test(t, resource.TestCase{
		IsUnitTest:               true,
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: cfg(anthropic.ID.String(), 200000),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PostApplyPostRefresh: []plancheck.PlanCheck{
						plancheck.ExpectEmptyPlan(),
					},
				},
				Check: resource.TestCheckResourceAttr("coderd_agents_model.sonnet", "provider_type", "anthropic"),
			},
			{
				// Changing only context_limit (ai_provider_id unchanged) must keep
				// provider_type known in the plan instead of "known after apply".
				Config: cfg(anthropic.ID.String(), 180000),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectKnownValue("coderd_agents_model.sonnet", tfjsonpath.New("provider_type"), knownvalue.StringExact("anthropic")),
					},
				},
				Check: resource.TestCheckResourceAttr("coderd_agents_model.sonnet", "provider_type", "anthropic"),
			},
			{
				// Changing ai_provider_id to a provider of a different type must
				// re-derive provider_type: unknown in the plan, openai after apply.
				Config: cfg(openai.ID.String(), 180000),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectUnknownValue("coderd_agents_model.sonnet", tfjsonpath.New("provider_type")),
					},
				},
				Check: resource.TestCheckResourceAttr("coderd_agents_model.sonnet", "provider_type", "openai"),
			},
		},
	})
}

// TestAccAgentsModelResourceACL covers the acl lifecycle: an omitted acl
// records the server list without managing it, a configured acl replaces the
// default Everyone entry and corrects out-of-band changes, and removing acl
// again leaves the server list unchanged.
func TestAccAgentsModelResourceACL(t *testing.T) {
	t.Parallel()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("Acceptance tests are disabled.")
	}
	ctx := t.Context()
	client := integration.StartCoder(ctx, t, "agents_model_acl_acc", integration.UseLicense)
	skipUnlessAgentsModelEndpoint(ctx, t, client)
	orgID := accDefaultOrganizationID(ctx, t, client)
	aiProvider := createAccAgentsModelAIProvider(ctx, t, client)
	member, err := client.CreateUserWithOrgs(ctx, codersdk.CreateUserRequestWithOrgs{
		Email:           "agents-acl@coder.com",
		Username:        "agents-acl",
		Password:        "SomeSecurePassword!",
		UserLoginType:   codersdk.LoginTypePassword,
		OrganizationIDs: []uuid.UUID{orgID},
	})
	require.NoError(t, err)
	group, err := client.CreateGroup(ctx, orgID, codersdk.CreateGroupRequest{Name: "agents-acl"})
	require.NoError(t, err)

	cfg := func(acl string) string {
		return fmt.Sprintf(`
provider "coderd" {
  url   = %q
  token = %q
}

resource "coderd_agents_model" "sonnet" {
  ai_provider_id = %q
  model          = "claude-3-5-sonnet-20241022"
  context_limit  = 200000
  %s
}
`, client.URL.String(), client.SessionToken(), aiProvider.ID.String(), acl)
	}
	managed := cfg(fmt.Sprintf(`acl = {
    users  = [%q]
    groups = [%q]
  }`, member.ID, group.ID))

	var modelID uuid.UUID
	checkManagedACL := checkAgentsACL("coderd_agents_model.sonnet", []uuid.UUID{member.ID}, []uuid.UUID{group.ID}, func() (users, groups []uuid.UUID, err error) {
		acl, err := client.ChatModelACL(ctx, orgID, modelID)
		for _, user := range acl.Users {
			users = append(users, user.ID)
		}
		for _, group := range acl.Groups {
			groups = append(groups, group.ID)
		}
		return users, groups, err
	})

	resource.Test(t, resource.TestCase{
		IsUnitTest:               true,
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: cfg(""),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue("coderd_agents_model.sonnet", tfjsonpath.New("acl").AtMapKey("users"), knownvalue.SetExact([]knownvalue.Check{})),
					statecheck.ExpectKnownValue("coderd_agents_model.sonnet", tfjsonpath.New("acl").AtMapKey("groups"), knownvalue.SetExact([]knownvalue.Check{knownvalue.StringExact(orgID.String())})),
				},
				Check: resource.TestCheckResourceAttrWith("coderd_agents_model.sonnet", "id", func(value string) error {
					id, err := uuid.Parse(value)
					modelID = id
					return err
				}),
			},
			{
				Config: managed,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction("coderd_agents_model.sonnet", plancheck.ResourceActionUpdate),
					},
				},
				Check: checkManagedACL,
			},
			{
				PreConfig: func() {
					require.NoError(t, client.UpdateChatModelACL(ctx, orgID, modelID, codersdk.UpdateChatModelACLRequest{
						GroupRoles: map[string]codersdk.ChatRole{orgID.String(): codersdk.ChatRoleRead},
					}))
				},
				Config: managed,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction("coderd_agents_model.sonnet", plancheck.ResourceActionUpdate),
					},
				},
				Check: checkManagedACL,
			},
			{
				ResourceName:      "coderd_agents_model.sonnet",
				ImportState:       true,
				ImportStateVerify: true,
				ImportStateIdFunc: func(s *terraform.State) (string, error) {
					return orgID.String() + "/" + modelID.String(), nil
				},
			},
			{
				Config: cfg(""),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectEmptyPlan(),
					},
				},
				Check: checkManagedACL,
			},
		},
	})
}

func skipUnlessAgentsModelEndpoint(ctx context.Context, t *testing.T, client *codersdk.Client) {
	t.Helper()
	organizationID := accDefaultOrganizationID(ctx, t, client)
	_, err := codersdk.NewExperimentalClient(client).ChatModels(ctx, organizationID)
	if err != nil {
		var sdkErr *codersdk.Error
		if errors.As(err, &sdkErr) && sdkErr.StatusCode() == http.StatusNotFound {
			t.Skipf("deployment does not support org-scoped chat models: %s", err)
		}
		require.NoError(t, err, "probe org-scoped chat models")
	}
}

func accDefaultOrganization(ctx context.Context, t *testing.T, client *codersdk.Client) codersdk.Organization {
	t.Helper()
	organizations, err := client.Organizations(ctx)
	require.NoError(t, err, "list organizations")
	require.NotEmpty(t, organizations, "first user must belong to an organization")
	return organizations[0]
}

func accDefaultOrganizationID(ctx context.Context, t *testing.T, client *codersdk.Client) uuid.UUID {
	return accDefaultOrganization(ctx, t, client).ID
}

func createAccAgentsModelAIProviderOfType(ctx context.Context, t *testing.T, client *codersdk.Client, req codersdk.CreateAIProviderRequest) codersdk.AIProvider {
	t.Helper()
	provider, err := client.CreateAIProvider(ctx, req)
	require.NoError(t, err, "create AI provider for Agents model acceptance test")
	t.Cleanup(func() {
		_ = client.DeleteAIProvider(context.Background(), provider.ID.String())
	})
	return provider
}

func createAccAgentsModelAIProvider(ctx context.Context, t *testing.T, client *codersdk.Client) codersdk.AIProvider {
	t.Helper()
	return createAccAgentsModelAIProviderOfType(ctx, t, client, codersdk.CreateAIProviderRequest{
		Type:        codersdk.AIProviderTypeAnthropic,
		Name:        "anthropic-agents-model-acc",
		DisplayName: "Anthropic Agents Model Acceptance",
		Enabled:     true,
		BaseURL:     "https://api.anthropic.com",
		APIKeys:     []string{"sk-ant-api03-test-primary"},
	})
}

func createAccAgentsModelOpenAIProvider(ctx context.Context, t *testing.T, client *codersdk.Client) codersdk.AIProvider {
	t.Helper()
	return createAccAgentsModelAIProviderOfType(ctx, t, client, codersdk.CreateAIProviderRequest{
		Type:        codersdk.AIProviderTypeOpenAI,
		Name:        "openai-agents-model-acc",
		DisplayName: "OpenAI Agents Model Acceptance",
		Enabled:     true,
		BaseURL:     "https://api.openai.com",
		APIKeys:     []string{"sk-test-primary-000000"},
	})
}

func decodeAgentsModelConfigForTest(t *testing.T, raw string) *codersdk.ChatModelCallConfig {
	t.Helper()
	var config codersdk.ChatModelCallConfig
	require.NoError(t, json.Unmarshal([]byte(raw), &config))
	return &config
}

// importStateCheckModelConfigEquivalent verifies the imported model_config is
// semantically equal to want by canonicalizing both through the SDK type, since
// ImportStateVerify only compares bytes and Coder's field ordering differs from
// jsonencode's.
func importStateCheckModelConfigEquivalent(want *string) resource.ImportStateCheckFunc {
	return func(states []*terraform.InstanceState) error {
		wantCanonical, err := agentsModelConfigCanonicalJSON(*want)
		if err != nil {
			return fmt.Errorf("canonicalize expected model_config: %w", err)
		}
		for _, s := range states {
			got, ok := s.Attributes["model_config"]
			if !ok {
				continue
			}
			gotCanonical, err := agentsModelConfigCanonicalJSON(got)
			if err != nil {
				return fmt.Errorf("canonicalize imported model_config: %w", err)
			}
			if gotCanonical != wantCanonical {
				return fmt.Errorf("imported model_config %q not equivalent to %q", got, *want)
			}
			return nil
		}
		return fmt.Errorf("imported state has no resource with model_config")
	}
}

func testCheckAgentsModelConfig(maxOutputTokens int64, temperature float64) resource.TestCheckFunc {
	return resource.TestCheckResourceAttrWith("coderd_agents_model.sonnet", "model_config", func(value string) error {
		var config codersdk.ChatModelCallConfig
		if err := json.Unmarshal([]byte(value), &config); err != nil {
			return err
		}
		if config.MaxOutputTokens == nil || *config.MaxOutputTokens != maxOutputTokens {
			return fmt.Errorf("expected max_output_tokens %d, got %v", maxOutputTokens, config.MaxOutputTokens)
		}
		if config.Temperature == nil || *config.Temperature != temperature {
			return fmt.Errorf("expected temperature %f, got %v", temperature, config.Temperature)
		}
		return nil
	})
}

// legacyCoderdProvider mimics the pre-organization-scoped provider (<= 0.0.23)
// closely enough to write state whose coderd_agents_model lacks
// organization_id, without talking to any server.
type legacyCoderdProvider struct {
	model codersdk.ChatModel
}

var _ provider.Provider = (*legacyCoderdProvider)(nil)

func (*legacyCoderdProvider) Metadata(_ context.Context, _ provider.MetadataRequest, resp *provider.MetadataResponse) {
	resp.TypeName = "coderd"
}

func (*legacyCoderdProvider) Schema(_ context.Context, _ provider.SchemaRequest, resp *provider.SchemaResponse) {
	resp.Schema = providerschema.Schema{
		Attributes: map[string]providerschema.Attribute{
			"url":   providerschema.StringAttribute{Optional: true},
			"token": providerschema.StringAttribute{Optional: true},
		},
	}
}

func (*legacyCoderdProvider) Configure(context.Context, provider.ConfigureRequest, *provider.ConfigureResponse) {
}

func (*legacyCoderdProvider) DataSources(context.Context) []func() datasource.DataSource {
	return nil
}

func (p *legacyCoderdProvider) Resources(context.Context) []func() frameworkresource.Resource {
	return []func() frameworkresource.Resource{
		func() frameworkresource.Resource { return &legacyAgentsModelResource{model: p.model} },
		func() frameworkresource.Resource { return &legacyDefaultAgentsModelResource{} },
	}
}

// legacyAgentsModelResource reproduces the old coderd_agents_model schema:
// the current one minus organization_id, with server-computed values canned.
type legacyAgentsModelResource struct {
	model codersdk.ChatModel
}

var _ frameworkresource.Resource = (*legacyAgentsModelResource)(nil)

type legacyAgentsModelModel struct {
	ID                   types.String `tfsdk:"id"`
	AIProviderID         types.String `tfsdk:"ai_provider_id"`
	ProviderType         types.String `tfsdk:"provider_type"`
	Model                types.String `tfsdk:"model"`
	DisplayName          types.String `tfsdk:"display_name"`
	Enabled              types.Bool   `tfsdk:"enabled"`
	ContextLimit         types.Int64  `tfsdk:"context_limit"`
	CompressionThreshold types.Int64  `tfsdk:"compression_threshold"`
	ModelConfig          types.String `tfsdk:"model_config"`
	CreatedAt            types.Int64  `tfsdk:"created_at"`
	UpdatedAt            types.Int64  `tfsdk:"updated_at"`
}

func (*legacyAgentsModelResource) Metadata(_ context.Context, req frameworkresource.MetadataRequest, resp *frameworkresource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_agents_model"
}

func (*legacyAgentsModelResource) Schema(_ context.Context, _ frameworkresource.SchemaRequest, resp *frameworkresource.SchemaResponse) {
	resp.Schema = resourceschema.Schema{
		Attributes: map[string]resourceschema.Attribute{
			"id":                    resourceschema.StringAttribute{Computed: true},
			"ai_provider_id":        resourceschema.StringAttribute{Required: true},
			"provider_type":         resourceschema.StringAttribute{Computed: true},
			"model":                 resourceschema.StringAttribute{Required: true},
			"display_name":          resourceschema.StringAttribute{Optional: true, Computed: true},
			"enabled":               resourceschema.BoolAttribute{Optional: true, Computed: true},
			"context_limit":         resourceschema.Int64Attribute{Required: true},
			"compression_threshold": resourceschema.Int64Attribute{Optional: true, Computed: true},
			"model_config":          resourceschema.StringAttribute{Optional: true},
			"created_at":            resourceschema.Int64Attribute{Computed: true},
			"updated_at":            resourceschema.Int64Attribute{Computed: true},
		},
	}
}

func (r *legacyAgentsModelResource) Create(ctx context.Context, req frameworkresource.CreateRequest, resp *frameworkresource.CreateResponse) {
	var plan legacyAgentsModelModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	plan.ID = types.StringValue(r.model.ID.String())
	plan.ProviderType = types.StringValue("anthropic")
	plan.DisplayName = types.StringValue(r.model.DisplayName)
	plan.Enabled = types.BoolValue(r.model.Enabled)
	plan.CompressionThreshold = types.Int64Value(int64(r.model.CompressionThreshold))
	plan.CreatedAt = types.Int64Value(r.model.CreatedAt.Unix())
	plan.UpdatedAt = types.Int64Value(r.model.UpdatedAt.Unix())
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (*legacyAgentsModelResource) Read(context.Context, frameworkresource.ReadRequest, *frameworkresource.ReadResponse) {
}

func (*legacyAgentsModelResource) Update(context.Context, frameworkresource.UpdateRequest, *frameworkresource.UpdateResponse) {
}

func (*legacyAgentsModelResource) Delete(context.Context, frameworkresource.DeleteRequest, *frameworkresource.DeleteResponse) {
}

// legacyDefaultAgentsModelResource reproduces the v0.0.23
// coderd_default_agents_model schema and writes its state without a server.
type legacyDefaultAgentsModelResource struct{}

var _ frameworkresource.Resource = (*legacyDefaultAgentsModelResource)(nil)

type legacyDefaultAgentsModelModel struct {
	ID      types.String `tfsdk:"id"`
	ModelID types.String `tfsdk:"model_id"`
}

func (*legacyDefaultAgentsModelResource) Metadata(_ context.Context, req frameworkresource.MetadataRequest, resp *frameworkresource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_default_agents_model"
}

func (*legacyDefaultAgentsModelResource) Schema(_ context.Context, _ frameworkresource.SchemaRequest, resp *frameworkresource.SchemaResponse) {
	resp.Schema = resourceschema.Schema{
		Attributes: map[string]resourceschema.Attribute{
			"id":       resourceschema.StringAttribute{Computed: true},
			"model_id": resourceschema.StringAttribute{Required: true},
		},
	}
}

func (*legacyDefaultAgentsModelResource) Create(ctx context.Context, req frameworkresource.CreateRequest, resp *frameworkresource.CreateResponse) {
	var plan legacyDefaultAgentsModelModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	plan.ID = types.StringValue("default")
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (*legacyDefaultAgentsModelResource) Read(context.Context, frameworkresource.ReadRequest, *frameworkresource.ReadResponse) {
}

func (*legacyDefaultAgentsModelResource) Update(context.Context, frameworkresource.UpdateRequest, *frameworkresource.UpdateResponse) {
}

func (*legacyDefaultAgentsModelResource) Delete(context.Context, frameworkresource.DeleteRequest, *frameworkresource.DeleteResponse) {
}

// fakeChatModelServer serves the provider Configure endpoints plus the
// organization-scoped chat model routes the real provider uses after upgrade.
func fakeChatModelServer(t *testing.T, orgID uuid.UUID, model codersdk.ChatModel, patched *atomic.Bool) *httptest.Server {
	t.Helper()
	writeJSON := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		require.NoError(t, json.NewEncoder(w).Encode(v))
	}
	modelPath := fmt.Sprintf("/api/v2/organizations/%s/chats/models/%s", orgID, model.ID)
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		// Configure fetches the current user and entitlements; the user
		// payload decodes acceptably for both.
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"id":"%s","username":"admin","organization_ids":["%s"]}`, uuid.NewString(), orgID)
	})
	mux.HandleFunc("GET "+modelPath, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, model)
	})
	mux.HandleFunc("PATCH "+modelPath, func(w http.ResponseWriter, _ *http.Request) {
		patched.Store(true)
		writeJSON(w, model)
	})
	mux.HandleFunc("DELETE "+modelPath, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET "+modelPath+"/acl", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, everyoneChatModelACL(orgID))
	})
	mux.HandleFunc("GET /api/v2/ai/providers/"+model.AIProviderID.String(), func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, codersdk.AIProvider{ID: model.AIProviderID, Type: "anthropic"})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func everyoneChatModelACL(orgID uuid.UUID) codersdk.ChatModelACL {
	return codersdk.ChatModelACL{
		Users:  []codersdk.ChatUser{},
		Groups: []codersdk.ChatGroup{{Group: codersdk.Group{ID: orgID, Name: "Everyone", OrganizationID: orgID}, Role: codersdk.ChatRoleRead}},
	}
}

// TestAgentsModelLegacyStateAdoption upgrades state written by the
// pre-organization-scoped schema: step 1 writes state without organization_id,
// step 2 runs the real provider with organization_id added to config and must
// adopt it via an in-place update (never a replace, which would delete against
// an unknown organization).
func TestAgentsModelLegacyStateAdoption(t *testing.T) {
	t.Parallel()

	orgID := uuid.New()
	ts := time.Unix(1700000000, 0).UTC()
	model := codersdk.ChatModel{
		ID:                   uuid.New(),
		OrganizationID:       orgID,
		AIProviderID:         uuid.New(),
		Model:                "claude-3-5-sonnet-20241022",
		DisplayName:          "Claude Sonnet",
		Enabled:              true,
		ContextLimit:         200000,
		CompressionThreshold: 70,
		CreatedAt:            ts,
		UpdatedAt:            ts,
	}

	var patched atomic.Bool
	srv := fakeChatModelServer(t, orgID, model, &patched)

	providerBlock := `provider "coderd" {
  url   = "` + srv.URL + `"
  token = "test-token"
}
`
	resourceArgs := `  ai_provider_id = "` + model.AIProviderID.String() + `"
  model          = "` + model.Model + `"
  context_limit  = 200000
}
`
	legacyFactories := map[string]func() (tfprotov6.ProviderServer, error){
		"coderd": providerserver.NewProtocol6WithError(&legacyCoderdProvider{model: model}),
	}

	resource.Test(t, resource.TestCase{
		IsUnitTest: true,
		Steps: []resource.TestStep{
			{
				ProtoV6ProviderFactories: legacyFactories,
				Config: providerBlock + `
resource "coderd_agents_model" "test" {
` + resourceArgs,
			},
			{
				ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
				Config: providerBlock + `
resource "coderd_agents_model" "test" {
  organization_id = "` + orgID.String() + `"
` + resourceArgs,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction("coderd_agents_model.test", plancheck.ResourceActionUpdate),
					},
				},
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue("coderd_agents_model.test", tfjsonpath.New("organization_id"), knownvalue.StringExact(orgID.String())),
				},
			},
		},
	})

	require.False(t, patched.Load(), "expected the adoption apply to skip the empty model PATCH")
}

// TestAgentsModelUnknownOrganizationReplacement moves a model to an
// organization_id that is unknown at plan time (a terraform_data output). The
// plan must conservatively force replacement — matching the framework's stock
// RequiresReplaceIfConfigured, which has no unknown guard either — because
// deferring on unknown would downgrade a real organization move to an
// in-place update that PATCHes the old organization and silently ignores the
// configured one. The apply must delete the model from the old organization
// and recreate it in the resolved one.
func TestAgentsModelUnknownOrganizationReplacement(t *testing.T) {
	t.Parallel()

	orgA := uuid.New()
	orgB := uuid.New()
	providerID := uuid.New()
	ts := time.Unix(1700000000, 0).UTC()
	newModel := func(orgID uuid.UUID) codersdk.ChatModel {
		return codersdk.ChatModel{
			ID:                   uuid.New(),
			OrganizationID:       orgID,
			AIProviderID:         providerID,
			Model:                "claude-3-5-sonnet-20241022",
			DisplayName:          "Claude Sonnet",
			Enabled:              true,
			ContextLimit:         200000,
			CompressionThreshold: 70,
			CreatedAt:            ts,
			UpdatedAt:            ts,
		}
	}
	modelA := newModel(orgA)
	modelB := newModel(orgB)

	writeJSON := func(w http.ResponseWriter, status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		require.NoError(t, json.NewEncoder(w).Encode(v))
	}
	var deletedFromA, createdInB atomic.Bool
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		// Configure fetches the current user and entitlements; the user
		// payload decodes acceptably for both.
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"id":"%s","username":"admin","organization_ids":["%s"]}`, uuid.NewString(), orgA)
	})
	mux.HandleFunc(fmt.Sprintf("POST /api/v2/organizations/%s/chats/models", orgA), func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusCreated, modelA)
	})
	mux.HandleFunc(fmt.Sprintf("GET /api/v2/organizations/%s/chats/models/%s", orgA, modelA.ID), func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, modelA)
	})
	mux.HandleFunc(fmt.Sprintf("DELETE /api/v2/organizations/%s/chats/models/%s", orgA, modelA.ID), func(w http.ResponseWriter, _ *http.Request) {
		deletedFromA.Store(true)
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc(fmt.Sprintf("POST /api/v2/organizations/%s/chats/models", orgB), func(w http.ResponseWriter, _ *http.Request) {
		createdInB.Store(true)
		writeJSON(w, http.StatusCreated, modelB)
	})
	mux.HandleFunc(fmt.Sprintf("GET /api/v2/organizations/%s/chats/models/%s", orgB, modelB.ID), func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, modelB)
	})
	mux.HandleFunc(fmt.Sprintf("DELETE /api/v2/organizations/%s/chats/models/%s", orgB, modelB.ID), func(w http.ResponseWriter, _ *http.Request) {
		// Post-test destroy cleanup.
		w.WriteHeader(http.StatusNoContent)
	})
	for _, m := range []codersdk.ChatModel{modelA, modelB} {
		mux.HandleFunc(fmt.Sprintf("GET /api/v2/organizations/%s/chats/models/%s/acl", m.OrganizationID, m.ID), func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, http.StatusOK, everyoneChatModelACL(m.OrganizationID))
		})
	}
	mux.HandleFunc("GET /api/v2/ai/providers/"+providerID.String(), func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, codersdk.AIProvider{ID: providerID, Type: "anthropic"})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	providerBlock := `provider "coderd" {
  url   = "` + srv.URL + `"
  token = "test-token"
}
`
	resourceArgs := `  ai_provider_id = "` + providerID.String() + `"
  model          = "claude-3-5-sonnet-20241022"
  context_limit  = 200000
}
`
	resource.Test(t, resource.TestCase{
		IsUnitTest:               true,
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: providerBlock + `
resource "coderd_agents_model" "test" {
  organization_id = "` + orgA.String() + `"
` + resourceArgs,
			},
			{
				// terraform_data.org is new in this step, so its output is
				// unknown while the move is planned.
				Config: providerBlock + `
resource "terraform_data" "org" {
  input = "` + orgB.String() + `"
}

resource "coderd_agents_model" "test" {
  organization_id = terraform_data.org.output
` + resourceArgs,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction("coderd_agents_model.test", plancheck.ResourceActionReplace),
					},
				},
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue("coderd_agents_model.test", tfjsonpath.New("organization_id"), knownvalue.StringExact(orgB.String())),
					statecheck.ExpectKnownValue("coderd_agents_model.test", tfjsonpath.New("id"), knownvalue.StringExact(modelB.ID.String())),
				},
			},
		},
	})

	require.True(t, deletedFromA.Load(), "expected the replace to DELETE the model in the prior organization")
	require.True(t, createdInB.Load(), "expected the replace to recreate the model in the resolved organization")
}

// recordedChatModelServer is a fake Coder that keeps chat models in memory.
// Each response holds the model_config that a real server returned for the one
// last sent. The test supplies those as recordings, so the fake has none of the
// rules under test. A PATCH changes model_config only.
func recordedChatModelServer(t *testing.T, aiProviderID uuid.UUID, answers map[string]string) *httptest.Server {
	t.Helper()
	orgID := uuid.New()
	encode := func(config *codersdk.ChatModelCallConfig) string {
		encoded, err := json.Marshal(config)
		assert.NoError(t, err)
		return string(encoded)
	}
	answerFor := map[string]*codersdk.ChatModelCallConfig{}
	for sent, answer := range answers {
		answerFor[encode(decodeAgentsModelConfigForTest(t, sent))] = decodeAgentsModelConfigForTest(t, answer)
	}
	var mu sync.Mutex
	models := map[uuid.UUID]codersdk.ChatModel{}

	writeJSON := func(w http.ResponseWriter, status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		assert.NoError(t, json.NewEncoder(w).Encode(v))
	}
	writeModel := func(w http.ResponseWriter, status int, id uuid.UUID) {
		mu.Lock()
		model, ok := models[id]
		mu.Unlock()
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		sent := encode(model.ModelConfig)
		model.ModelConfig, ok = answerFor[sent]
		if !ok {
			t.Errorf("no recorded answer for model_config %s", sent)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		writeJSON(w, status, model)
	}
	modelID := func(r *http.Request) uuid.UUID {
		id, err := uuid.Parse(r.PathValue("id"))
		assert.NoError(t, err)
		return id
	}

	const modelsPath = "/api/v2/organizations/{org}/chats/models"
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		// Configure fetches the current user and entitlements; the user
		// payload decodes acceptably for both.
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"id":"%s","username":"admin","organization_ids":["%s"]}`, uuid.NewString(), orgID)
	})
	mux.HandleFunc("GET /api/v2/organizations/{org}", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, codersdk.Organization{
			MinimalOrganization: codersdk.MinimalOrganization{ID: orgID, Name: r.PathValue("org")},
		})
	})
	mux.HandleFunc("POST "+modelsPath, func(w http.ResponseWriter, r *http.Request) {
		var req codersdk.CreateChatModelRequest
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&req))
		ts := time.Unix(1700000000, 0).UTC()
		model := codersdk.ChatModel{
			ID:                   uuid.New(),
			OrganizationID:       orgID,
			AIProviderID:         aiProviderID,
			Model:                req.Model,
			DisplayName:          req.Model,
			Enabled:              true,
			ContextLimit:         *req.ContextLimit,
			CompressionThreshold: 70,
			ModelConfig:          req.ModelConfig,
			CreatedAt:            ts,
			UpdatedAt:            ts,
		}
		mu.Lock()
		models[model.ID] = model
		mu.Unlock()
		writeModel(w, http.StatusCreated, model.ID)
	})
	mux.HandleFunc("GET "+modelsPath+"/{id}", func(w http.ResponseWriter, r *http.Request) {
		writeModel(w, http.StatusOK, modelID(r))
	})
	mux.HandleFunc("PATCH "+modelsPath+"/{id}", func(w http.ResponseWriter, r *http.Request) {
		var req codersdk.UpdateChatModelRequest
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&req))
		id := modelID(r)
		mu.Lock()
		if model, ok := models[id]; ok && req.ModelConfig != nil {
			model.ModelConfig = req.ModelConfig
			models[id] = model
		}
		mu.Unlock()
		writeModel(w, http.StatusOK, id)
	})
	mux.HandleFunc("DELETE "+modelsPath+"/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := modelID(r)
		mu.Lock()
		delete(models, id)
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET "+modelsPath+"/{id}/acl", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, everyoneChatModelACL(orgID))
	})
	mux.HandleFunc("GET /api/v2/ai/providers/{id}", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, codersdk.AIProvider{ID: aiProviderID, Type: "openai"})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// TestAgentsModelReasoningEffortMax runs a model_config that sets
// reasoning_effort.max through the Terraform lifecycle against the answers of
// Coder before and after coder/coder#33762. CI's Coder image is a release from
// before that change, so the acceptance tests do not cover the answers after
// it.
func TestAgentsModelReasoningEffortMax(t *testing.T) {
	t.Parallel()

	const (
		withMax        = `{"reasoning_effort":{"default":"medium","max":"high"}}`
		withMaxAndList = `{"capabilities":{"reasoning_efforts":["low","medium","high","xhigh"]},"reasoning_effort":{"default":"medium","max":"high"}}`
	)
	aiProviderID := uuid.New()
	config := func(srv *httptest.Server, modelConfig string) string {
		return fmt.Sprintf(`
provider "coderd" {
  url   = %q
  token = "test-token"
}

resource "coderd_agents_model" "test" {
  ai_provider_id = %q
  model          = "gpt-5.2"
  context_limit  = 200000
  model_config   = %q
}
`, srv.URL, aiProviderID, modelConfig)
	}

	// The harness fails an apply step unless the plans after it, before and
	// after a refresh, are empty.
	t.Run("NotReturned", func(t *testing.T) {
		t.Parallel()
		// Recorded from a build of coder/coder#33762 at 82b5a7b750 for
		// gpt-5.2, which Coder knows to accept none, low, medium, high and
		// xhigh.
		srv := recordedChatModelServer(t, aiProviderID, map[string]string{
			withMax:        `{"reasoning_effort":{"default":"medium"},"capabilities":{"reasoning_efforts":["none","low","medium","high"]}}`,
			withMaxAndList: `{"reasoning_effort":{"default":"medium"},"capabilities":{"reasoning_efforts":["low","medium","high"]}}`,
		})
		resource.Test(t, resource.TestCase{
			IsUnitTest:               true,
			ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
			Steps: []resource.TestStep{
				{
					Config: config(srv, withMax),
				},
				{
					Config: config(srv, withMaxAndList),
				},
			},
		})
	})

	t.Run("ListDropped", func(t *testing.T) {
		t.Parallel()
		// Recorded from Coder v2.40.2, which does not know the list.
		srv := recordedChatModelServer(t, aiProviderID, map[string]string{
			withMax:        withMax,
			withMaxAndList: withMax,
		})
		listDropped := regexp.MustCompile(`capabilities\.reasoning_efforts not supported by this Coder deployment`)
		resource.Test(t, resource.TestCase{
			IsUnitTest:               true,
			ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
			Steps: []resource.TestStep{
				{
					Config:      config(srv, withMaxAndList),
					ExpectError: listDropped,
				},
				{
					Config: config(srv, withMax),
				},
				{
					Config:      config(srv, withMaxAndList),
					ExpectError: listDropped,
				},
			},
		})
	})
}
