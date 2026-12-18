package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/coder/coder/v2/codersdk"
	"github.com/hashicorp/terraform-plugin-framework-jsontypes/jsontypes"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/attr/xattr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

// agentsModelConfigType canonicalizes model_config through codersdk.ChatModelCallConfig
// so the value the user writes and the value Coder stores back compare equal.
type agentsModelConfigType struct {
	jsontypes.NormalizedType
}

var _ basetypes.StringTypable = agentsModelConfigType{}

// String implements basetypes.StringTypable.
func (t agentsModelConfigType) String() string {
	return "agentsModelConfigType"
}

// ValueType implements basetypes.StringTypable.
func (t agentsModelConfigType) ValueType(ctx context.Context) attr.Value {
	return agentsModelConfigValue{}
}

// Equal implements basetypes.StringTypable.
func (t agentsModelConfigType) Equal(o attr.Type) bool {
	if o, ok := o.(agentsModelConfigType); ok {
		return t.NormalizedType.Equal(o.NormalizedType)
	}
	return false
}

// ValueFromString implements basetypes.StringTypable.
func (t agentsModelConfigType) ValueFromString(ctx context.Context, in basetypes.StringValue) (basetypes.StringValuable, diag.Diagnostics) {
	return agentsModelConfigValue{Normalized: jsontypes.Normalized{StringValue: in}}, nil
}

// ValueFromTerraform implements basetypes.StringTypable.
func (t agentsModelConfigType) ValueFromTerraform(ctx context.Context, in tftypes.Value) (attr.Value, error) {
	attrValue, err := t.NormalizedType.ValueFromTerraform(ctx, in)
	if err != nil {
		return nil, err
	}
	normalized, ok := attrValue.(jsontypes.Normalized)
	if !ok {
		return nil, fmt.Errorf("unexpected type %T, expected jsontypes.Normalized", attrValue)
	}
	return agentsModelConfigValue{Normalized: normalized}, nil
}

type agentsModelConfigValue struct {
	jsontypes.Normalized
}

var (
	_ basetypes.StringValuableWithSemanticEquals = agentsModelConfigValue{}
	_ xattr.ValidateableAttribute                = agentsModelConfigValue{}
)

func newAgentsModelConfigNull() agentsModelConfigValue {
	return agentsModelConfigValue{Normalized: jsontypes.NewNormalizedNull()}
}

func newAgentsModelConfigValue(value string) agentsModelConfigValue {
	return agentsModelConfigValue{Normalized: jsontypes.NewNormalizedValue(value)}
}

// Type implements basetypes.StringValuable.
func (v agentsModelConfigValue) Type(context.Context) attr.Type {
	return agentsModelConfigType{}
}

// Equal implements basetypes.StringValuable.
func (v agentsModelConfigValue) Equal(o attr.Value) bool {
	if o, ok := o.(agentsModelConfigValue); ok {
		return v.Normalized.Equal(o.Normalized)
	}
	return false
}

// StringSemanticEquals treats two model_config docs as equal when Coder holds
// them as the same config; falls back to JSON comparison if either fails to
// decode.
func (v agentsModelConfigValue) StringSemanticEquals(ctx context.Context, newValuable basetypes.StringValuable) (bool, diag.Diagnostics) {
	var diags diag.Diagnostics

	newValue, ok := newValuable.(agentsModelConfigValue)
	if !ok {
		diags.AddError(
			"Semantic Equality Check Error",
			fmt.Sprintf("Expected value type %T but got %T. Please report this to the provider developers.", v, newValuable),
		)
		return false, diags
	}

	equal, err := agentsModelConfigEqual(v.ValueString(), newValue.ValueString())
	if err != nil {
		return v.Normalized.StringSemanticEquals(ctx, newValue.Normalized)
	}
	return equal, diags
}

func agentsModelConfigEqual(a, b string) (bool, error) {
	var configA, configB codersdk.ChatModelCallConfig
	if err := json.Unmarshal([]byte(a), &configA); err != nil {
		return false, err
	}
	if err := json.Unmarshal([]byte(b), &configB); err != nil {
		return false, err
	}
	// Coder returns reasoning_effort.max as stored before coder/coder#33762
	// and never after it, so only a pair where one document has a max can be
	// a config and what Coder returns for it.
	switch hasMaxA, hasMaxB := agentsModelConfigHasMax(configA), agentsModelConfigHasMax(configB); {
	case hasMaxA && !hasMaxB:
		agentsModelConfigMoveMax(&configA, configB.Capabilities.ReasoningEfforts)
	case hasMaxB && !hasMaxA:
		agentsModelConfigMoveMax(&configB, configA.Capabilities.ReasoningEfforts)
	}
	canonicalA, err := agentsModelConfigEncodeCanonical(&configA)
	if err != nil {
		return false, err
	}
	canonicalB, err := agentsModelConfigEncodeCanonical(&configB)
	if err != nil {
		return false, err
	}
	return canonicalA == canonicalB, nil
}

func agentsModelConfigHasMax(config codersdk.ChatModelCallConfig) bool {
	return config.ReasoningEffort != nil && config.ReasoningEffort.Max != nil
}

// agentsModelConfigMoveMax rewrites config, which has a reasoning_effort.max,
// the way Coder returns it since coder/coder#33762: without the max, and with
// capabilities.reasoning_efforts cut to the levels at or below it. With no list
// in config, Coder cuts the levels it knows the model to accept. The provider
// does not have those, so config takes the returned list when such a cut can
// produce it.
func agentsModelConfigMoveMax(config *codersdk.ChatModelCallConfig, returned []string) {
	scale := codersdk.ChatModelReasoningEffortValues()
	maxRank := slices.Index(scale, *config.ReasoningEffort.Max)
	config.ReasoningEffort.Max = nil
	if *config.ReasoningEffort == (codersdk.ChatModelReasoningEffortConfig{}) {
		config.ReasoningEffort = nil
	}
	if maxRank < 0 {
		return
	}
	var accepted []string
	within := 0
	for rank, level := range scale {
		if slices.Contains(config.Capabilities.ReasoningEfforts, level) {
			accepted = append(accepted, level)
			if rank <= maxRank {
				within = len(accepted)
			}
		}
	}
	if len(accepted) == 0 {
		highest := -1
		for _, level := range returned {
			rank := slices.Index(scale, level)
			if rank <= highest {
				return
			}
			highest = rank
		}
		// Coder returns a list only when the cut removed a level, which is
		// above the max and above every level it kept.
		if (highest <= maxRank || len(returned) == 1) && max(highest, maxRank) < len(scale)-1 {
			config.Capabilities.ReasoningEfforts = returned
		}
		return
	}
	// A call must send a level the model accepts, so the lowest one stays
	// when all of them are above the max.
	within = max(within, 1)
	// Coder returns the list as stored, in its order and with its repeats,
	// when the max removes no level.
	if within < len(accepted) {
		config.Capabilities.ReasoningEfforts = accepted[:within]
	}
}

// agentsModelConfigCanonicalJSON re-encodes a model_config document the way
// Coder stores and returns it, so equivalent documents compare equal.
func agentsModelConfigCanonicalJSON(raw string) (string, error) {
	var config codersdk.ChatModelCallConfig
	if err := json.Unmarshal([]byte(raw), &config); err != nil {
		return "", err
	}
	return agentsModelConfigEncodeCanonical(&config)
}

func agentsModelConfigEncodeCanonical(config *codersdk.ChatModelCallConfig) (string, error) {
	// Coder returns openai_config.reasoning_model as capabilities.reasoning
	// since coder/coder#32966.
	//nolint:staticcheck // Coder v2.38 to v2.40 only know the deprecated key.
	if openAI := config.OpenAIConfig; openAI != nil && openAI.ReasoningModel != nil {
		config.Capabilities.Reasoning = agentsModelConfigReasoning(config)
		openAI.ReasoningModel = nil
		if *openAI == (codersdk.ChatModelOpenAIConfig{}) {
			config.OpenAIConfig = nil
		}
	}
	// An empty list is Coder's unset. Left as a non-nil slice, it would encode
	// an empty capabilities object that Coder does not return.
	if len(config.Capabilities.ReasoningEfforts) == 0 {
		config.Capabilities.ReasoningEfforts = nil
	}
	encoded, err := json.Marshal(config)
	if err != nil {
		return "", err
	}
	return string(encoded), nil
}

// agentsModelConfigReasoning returns the reasoning override of a model_config
// under either of its keys. capabilities.reasoning wins, as it does in Coder.
func agentsModelConfigReasoning(config *codersdk.ChatModelCallConfig) *bool {
	switch {
	case config == nil:
		return nil
	case config.Capabilities.Reasoning != nil:
		return config.Capabilities.Reasoning
	case config.OpenAIConfig != nil:
		//nolint:staticcheck // Coder v2.38 to v2.40 only know the deprecated key.
		return config.OpenAIConfig.ReasoningModel
	}
	return nil
}

// agentsModelConfigSortedJSON re-encodes a JSON document with object keys sorted
// alphabetically (recursively) and compact spacing, matching Terraform's
// jsonencode output. Numbers are preserved verbatim via json.Number, so the only
// change is key order. The model_config read back from Coder is re-encoded from
// codersdk.ChatModelCallConfig in struct field order, which is not alphabetical;
// without this the byte string in state never matches the user's jsonencode
// config, and the framework's raw-byte plan guard (server_planresourcechange.go:
// PlannedState.Raw.Equal(PriorState.Raw)) then makes the first plan after import
// an update that changes nothing.
func agentsModelConfigSortedJSON(raw []byte) (string, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return "", err
	}
	encoded, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return string(encoded), nil
}

// agentsModelConfigNotEmptyValidator rejects an empty model_config (e.g. jsonencode({})):
// Coder collapses it to null, which would trip Terraform's post-apply consistency check.
type agentsModelConfigNotEmptyValidator struct{}

var _ validator.String = agentsModelConfigNotEmptyValidator{}

func (v agentsModelConfigNotEmptyValidator) Description(_ context.Context) string {
	return "model_config must contain at least one setting; omit the attribute entirely to use Coder's defaults."
}

func (v agentsModelConfigNotEmptyValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (v agentsModelConfigNotEmptyValidator) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	// Invalid JSON is left for the custom type's ValidateAttribute to report.
	canonical, err := agentsModelConfigCanonicalJSON(req.ConfigValue.ValueString())
	if err != nil {
		// Report valid JSON that can't decode into the SDK config (e.g. an array or primitive).
		if json.Valid([]byte(req.ConfigValue.ValueString())) {
			resp.Diagnostics.AddAttributeError(
				req.Path,
				"Invalid model_config",
				"model_config must be a JSON object compatible with Coder's chat model config schema.",
			)
		}
		return
	}
	if canonical == "{}" {
		resp.Diagnostics.AddAttributeError(
			req.Path,
			"Empty model_config",
			"model_config has no settings, so Coder would discard it and leave Terraform's state inconsistent. Omit the attribute entirely to use Coder's defaults.",
		)
	}
}

// agentsModelConfigNoDroppedKeysValidator rejects a model_config containing
// settings the provider would silently drop when decoding into
// codersdk.ChatModelCallConfig. Without it a removed or renamed field in the
// SDK type would drop the user's setting with no plan-time error, and semantic
// equality would hide the loss.
type agentsModelConfigNoDroppedKeysValidator struct{}

var _ validator.String = agentsModelConfigNoDroppedKeysValidator{}

func (v agentsModelConfigNoDroppedKeysValidator) Description(_ context.Context) string {
	return "model_config must only contain settings from the Coder chat model config schema this provider was built against; unrecognized settings would be silently dropped."
}

func (v agentsModelConfigNoDroppedKeysValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (v agentsModelConfigNoDroppedKeysValidator) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	// Invalid or non-object JSON is left for the custom type and the not-empty
	// validator to report.
	if _, err := agentsModelConfigCanonicalJSON(req.ConfigValue.ValueString()); err != nil {
		return
	}
	// The lenient decode above succeeded, so a strict failure can only be an
	// unknown field.
	var config codersdk.ChatModelCallConfig
	if err := config.UnmarshalStrict([]byte(req.ConfigValue.ValueString())); err != nil {
		resp.Diagnostics.AddAttributeError(
			req.Path,
			"Unrecognized model_config settings",
			fmt.Sprintf(
				"model_config contains a setting that is not part of the Coder chat model config schema this provider was built against, so it would be silently dropped before reaching Coder: %s. "+
					"If the setting is valid for your Coder deployment, upgrade the provider to a version built against your Coder release; otherwise remove it or fix the field name. "+
					"See https://pkg.go.dev/github.com/coder/coder/v2/codersdk#ChatModelCallConfig.",
				err,
			),
		)
	}
}
