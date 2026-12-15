package provider

import (
	"bytes"
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"
	"text/template"

	aibridgeutils "github.com/coder/coder/v2/aibridge/utils"
	"github.com/coder/coder/v2/codersdk"
	"github.com/coder/terraform-provider-coderd/integration"
	"github.com/google/uuid"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	fwresource "github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/hashicorp/terraform-plugin-testing/config"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
	"github.com/hashicorp/terraform-plugin-testing/tfversion"
	"github.com/stretchr/testify/require"
)

func testAIProviderTerraformVersionChecks() []tfversion.TerraformVersionCheck {
	return []tfversion.TerraformVersionCheck{
		tfversion.SkipBelow(tfversion.Version1_11_0),
	}
}

func TestAccAIProviderResource(t *testing.T) {
	t.Parallel()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("Acceptance tests are disabled.")
	}
	ctx := t.Context()
	client := integration.StartCoder(ctx, t, "ai_provider_acc", integration.UseLicense)

	cfg1 := testAccAIProviderResourceConfig{
		URL:              client.URL.String(),
		Token:            client.SessionToken(),
		OpenAIKey:        "sk-test-primary-000000",
		OpenAIKeyVersion: 1,
		OpenAIIcon:       "/icon/openai.svg",
		BedrockBaseURL:   "https://bedrock-runtime.us-east-1.amazonaws.com",
	}
	cfg2 := cfg1
	cfg2.OpenAIKey = "sk-test-primary-111111"
	cfg2.OpenAIKeyVersion = 2
	cfg2.OpenAIIcon = "/emojis/1f916.png"
	// Changing base_url to a different region must re-derive settings.bedrock.region.
	cfg3 := cfg2
	cfg3.BedrockBaseURL = "https://bedrock-runtime.us-west-2.amazonaws.com"
	cfg4 := cfg3
	cfg4.OpenAIKey = ""
	cfg4.OpenAIKeyVersion = 3
	// Removing icon from configuration clears it.
	cfg4.OpenAIIcon = ""

	resource.Test(t, resource.TestCase{
		IsUnitTest:               true,
		PreCheck:                 func() { testAccPreCheck(t) },
		TerraformVersionChecks:   testAIProviderTerraformVersionChecks(),
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: cfg1.String(t),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("coderd_ai_provider.openai", "name", "openai-acc"),
					resource.TestCheckResourceAttr("coderd_ai_provider.openai", "icon", cfg1.OpenAIIcon),
					resource.TestCheckResourceAttr("coderd_ai_provider.bedrock", "icon", ""),
					resource.TestCheckResourceAttr("coderd_ai_provider.openai", "api_key_masked", aibridgeutils.MaskSecret(cfg1.OpenAIKey)),
					resource.TestCheckNoResourceAttr("coderd_ai_provider.openai", "api_key_wo"),
					resource.TestCheckResourceAttr("coderd_ai_provider.bedrock", "settings.bedrock.region", "us-east-1"),
				),
			},
			{
				ResourceName:            "coderd_ai_provider.openai",
				ImportState:             true,
				ImportStateId:           "openai-acc",
				ImportStateVerify:       true,
				ImportStateVerifyIgnore: []string{"api_key_wo", "api_key_wo_version"},
			},
			{
				Config: cfg2.String(t),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("coderd_ai_provider.openai", "api_key_wo_version", "2"),
					resource.TestCheckResourceAttr("coderd_ai_provider.openai", "api_key_masked", aibridgeutils.MaskSecret(cfg2.OpenAIKey)),
					resource.TestCheckResourceAttr("coderd_ai_provider.openai", "icon", cfg2.OpenAIIcon),
				),
			},
			{
				Config: cfg3.String(t),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("coderd_ai_provider.bedrock", "settings.bedrock.region", "us-west-2"),
				),
			},
			{
				Config: cfg4.String(t),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckNoResourceAttr("coderd_ai_provider.openai", "api_key_masked"),
					resource.TestCheckResourceAttr("coderd_ai_provider.openai", "icon", ""),
				),
			},
		},
	})
}

type testAccAIProviderResourceConfig struct {
	URL              string
	Token            string
	OpenAIKey        string
	OpenAIKeyVersion int
	OpenAIIcon       string
	BedrockBaseURL   string
}

func (c testAccAIProviderResourceConfig) String(t *testing.T) string {
	t.Helper()
	const tpl = `
provider "coderd" {
  url   = "{{.URL}}"
  token = "{{.Token}}"
}

resource "coderd_ai_provider" "openai" {
  type         = "openai"
  name         = "openai-acc"
  display_name = "OpenAI Acceptance"
{{- if .OpenAIIcon}}
  icon         = "{{.OpenAIIcon}}"
{{- end}}
  enabled      = true
  base_url     = "https://api.openai.com/v1"

  api_key_wo         = "{{.OpenAIKey}}"
  api_key_wo_version = {{.OpenAIKeyVersion}}
}

resource "coderd_ai_provider" "bedrock" {
  type         = "bedrock"
  name         = "aws-bedrock-acc"
  display_name = "AWS Bedrock Acceptance"
  enabled      = true
  base_url     = "{{.BedrockBaseURL}}"

  settings = {
    bedrock = {
      # region omitted on purpose: it is derived from base_url.
      model            = "anthropic.claude-3-5-sonnet-20241022-v2:0"
      small_fast_model = "anthropic.claude-3-5-haiku-20241022-v1:0"
    }
  }
}
`
	var out bytes.Buffer
	require.NoError(t, template.Must(template.New("aiProviderResource").Parse(tpl)).Execute(&out, c))
	return out.String()
}

func TestAccAIProviderResourceClaudePlatformAWS(t *testing.T) {
	t.Parallel()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("Acceptance tests are disabled.")
	}
	ctx := t.Context()
	client := integration.StartCoder(ctx, t, "ai_provider_claude_acc")

	cfg := func(settings string) string {
		return fmt.Sprintf(`
provider "coderd" {
  url   = %q
  token = %q
}

resource "coderd_ai_provider" "claude_platform" {
  type     = "anthropic"
  name     = "claude-platform-acc"
  base_url = "https://aws-external-anthropic.us-east-1.api.aws"
  %s
}
`, client.URL.String(), client.SessionToken(), settings)
	}
	withWorkspace := func(id string) string {
		return cfg(fmt.Sprintf(`settings = {
    claude_platform_aws = {
      region       = "us-east-1"
      workspace_id = %q
    }
  }`, id))
	}

	steps := []resource.TestStep{
		{
			Config: withWorkspace("wrkspc_initial"),
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr("coderd_ai_provider.claude_platform", "settings.claude_platform_aws.region", "us-east-1"),
				resource.TestCheckResourceAttr("coderd_ai_provider.claude_platform", "settings.claude_platform_aws.workspace_id", "wrkspc_initial"),
			),
		},
		{
			ResourceName:      "coderd_ai_provider.claude_platform",
			ImportState:       true,
			ImportStateId:     "claude-platform-acc",
			ImportStateVerify: true,
		},
		{
			Config: withWorkspace("wrkspc_updated"),
			Check:  resource.TestCheckResourceAttr("coderd_ai_provider.claude_platform", "settings.claude_platform_aws.workspace_id", "wrkspc_updated"),
		},
		{
			Config: cfg(""),
			ConfigPlanChecks: resource.ConfigPlanChecks{
				PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction("coderd_ai_provider.claude_platform", plancheck.ResourceActionDestroyBeforeCreate),
				},
			},
			ConfigStateChecks: []statecheck.StateCheck{
				statecheck.ExpectKnownValue("coderd_ai_provider.claude_platform", tfjsonpath.New("settings"), knownvalue.Null()),
			},
		},
	}

	// Probe support because development builds can contain features newer than their version tag.
	probe, err := client.CreateAIProvider(ctx, codersdk.CreateAIProviderRequest{
		Type:    codersdk.AIProviderTypeAnthropic,
		Name:    "claude-platform-probe",
		BaseURL: "https://aws-external-anthropic.us-east-1.api.aws",
		Settings: codersdk.AIProviderSettings{ClaudePlatformAWS: &codersdk.AIProviderClaudePlatformAWSSettings{
			Region:      "us-east-1",
			WorkspaceID: "wrkspc_probe",
		}},
	})
	if err != nil && strings.Contains(err.Error(), "unknown settings type") {
		steps = []resource.TestStep{{
			Config:      withWorkspace("wrkspc_initial"),
			ExpectError: regexp.MustCompile("Unsupported Coder Version"),
		}}
	} else {
		require.NoError(t, err)
		require.NoError(t, client.DeleteAIProvider(ctx, probe.ID.String()))
	}

	resource.Test(t, resource.TestCase{
		IsUnitTest:               true,
		PreCheck:                 func() { testAccPreCheck(t) },
		TerraformVersionChecks:   testAIProviderTerraformVersionChecks(),
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps:                    steps,
	})
}

func TestAIProviderResourceSchemaValidation(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		body      string
		wantError string
	}{
		"api key requires version": {
			body: `resource "coderd_ai_provider" "test" {
  type       = "openai"
  name       = "openai-test"
  base_url   = "https://api.openai.com/v1"
  api_key_wo = "sk-test"
}
`,
			wantError: `api_key_wo_version`,
		},
		"bedrock known config requires region or credentials": {
			body: `resource "coderd_ai_provider" "test" {
  type     = "bedrock"
  name     = "bedrock-test"
  base_url = "https://example.com"

  settings = {
    bedrock = {}
  }
}
`,
			wantError: `type=bedrock requires bedrock settings`,
		},
		"bedrock access key requires secret": {
			body: `resource "coderd_ai_provider" "test" {
  type     = "bedrock"
  name     = "bedrock-test"
  base_url = "https://bedrock-runtime.us-east-1.amazonaws.com"

  settings = {
    bedrock = {
      access_key_wo          = "AKIATEST"
      credentials_wo_version = 1
    }
  }
}
`,
			wantError: `access_key_secret_wo`,
		},
		"bedrock secret requires version": {
			body: `resource "coderd_ai_provider" "test" {
  type     = "bedrock"
  name     = "bedrock-test"
  base_url = "https://bedrock-runtime.us-east-1.amazonaws.com"

  settings = {
    bedrock = {
      access_key_wo        = "AKIATEST"
      access_key_secret_wo = "secret"
    }
  }
}
`,
			wantError: `credentials_wo_version`,
		},
		"api key rejected for copilot": {
			body: `resource "coderd_ai_provider" "test" {
  type               = "copilot"
  name               = "copilot-test"
  base_url           = "https://api.githubcopilot.com"
  api_key_wo         = "sk-test"
  api_key_wo_version = 1
}
`,
			wantError: `(?s)api_key_wo\s+=.*type=copilot does not accept api_keys`,
		},
		"settings.bedrock rejected for anthropic": {
			body: `resource "coderd_ai_provider" "test" {
  type     = "anthropic"
  name     = "anthropic-test"
  base_url = "https://bedrock-runtime.us-east-1.amazonaws.com"

  settings = {
    bedrock = {
      region = "us-east-1"
    }
  }
}
`,
			wantError: "only valid for type=bedrock",
		},
		"invalid base url": {
			body: `resource "coderd_ai_provider" "test" {
  type     = "openai"
  name     = "openai-test"
  base_url = "not-a-url"
}
`,
			wantError: `base_url must be an absolute URL`,
		},
		"invalid base url while settings are unknown": {
			body: `resource "terraform_data" "claude_platform_aws" {
  input = {
    region       = "us-east-1"
    workspace_id = "wrkspc_test"
  }
}

resource "coderd_ai_provider" "test" {
  type     = "anthropic"
  name     = "claude-platform"
  base_url = "not-a-url"

  settings = {
    claude_platform_aws = terraform_data.claude_platform_aws.output
  }
}
`,
			wantError: `base_url must be an absolute URL`,
		},
		"empty settings rejected for non-bedrock": {
			body: `resource "coderd_ai_provider" "test" {
  type     = "openai"
  name     = "openai-test"
  base_url = "https://api.openai.com/v1"

  settings = {}
}
`,
			wantError: `Invalid Settings`,
		},
		"empty bedrock model rejected": {
			body: `resource "coderd_ai_provider" "test" {
  type     = "bedrock"
  name     = "bedrock-test"
  base_url = "https://bedrock.us-east-1.amazonaws.com"

  settings = {
    bedrock = {
      model = ""
    }
  }
}
`,
			wantError: `at least 1`,
		},
		"empty bedrock role_arn rejected": {
			body: `resource "coderd_ai_provider" "test" {
  type     = "bedrock"
  name     = "bedrock-test"
  base_url = "https://bedrock.us-east-1.amazonaws.com"

  settings = {
    bedrock = {
      role_arn = ""
    }
  }
}
`,
			wantError: `at least 1`,
		},
		"invalid bedrock protocol rejected": {
			body: `resource "coderd_ai_provider" "test" {
  type     = "bedrock"
  name     = "bedrock-test"
  base_url = "https://bedrock.us-east-1.amazonaws.com"

  settings = {
    bedrock = {
      region   = "us-east-1"
      protocol = "bogus"
    }
  }
}
`,
			wantError: `value must be one of`,
		},
		"mantle protocol requires region": {
			body: `resource "coderd_ai_provider" "test" {
  type     = "bedrock"
  name     = "bedrock-test"
  base_url = "https://bedrock-mantle.us-east-1.api.aws/anthropic"

  settings = {
    bedrock = {
      protocol = "mantle"
    }
  }
}
`,
			wantError: `region is required for the mantle protocol`,
		},
		"claude platform requires region": {
			body: `resource "coderd_ai_provider" "test" {
  type     = "anthropic"
  name     = "claude-platform"
  base_url = "https://aws-external-anthropic.us-east-1.api.aws"

  settings = {
    claude_platform_aws = {
      workspace_id = "wrkspc_test"
    }
  }
}
`,
			wantError: `(?s)attribute\s+"region"\s+is\s+required`,
		},
		"claude platform region cannot be empty": {
			body: `resource "coderd_ai_provider" "test" {
  type     = "anthropic"
  name     = "claude-platform"
  base_url = "https://aws-external-anthropic.us-east-1.api.aws"

  settings = {
    claude_platform_aws = {
      region       = ""
      workspace_id = "wrkspc_test"
    }
  }
}
`,
			wantError: `(?s)string length must be at\s+least\s+1`,
		},
		"claude platform requires workspace ID": {
			body: `resource "coderd_ai_provider" "test" {
  type     = "anthropic"
  name     = "claude-platform"
  base_url = "https://aws-external-anthropic.us-east-1.api.aws"

  settings = {
    claude_platform_aws = {
      region = "us-east-1"
    }
  }
}
`,
			wantError: `(?s)attribute\s+"workspace_id"\s+is\s+required`,
		},
		"claude platform settings conflict with bedrock": {
			wantError: `(?s)Attribute\s+"settings.bedrock"\s+cannot\s+be\s+specified\s+when`,
			body: `resource "coderd_ai_provider" "test" {
  type     = "anthropic"
  name     = "claude-platform"
  base_url = "https://api.anthropic.com"

  settings = {
    bedrock = {
      region = "us-east-1"
    }
    claude_platform_aws = {
      region       = "us-east-1"
      workspace_id = "wrkspc_test"
    }
  }
}
`,
		},
		"claude platform settings require anthropic": {
			wantError: "only valid for type=anthropic",
			body: `resource "coderd_ai_provider" "test" {
  type     = "openai"
  name     = "claude-platform"
  base_url = "https://api.openai.com/v1"

  settings = {
    claude_platform_aws = {
      region       = "us-east-1"
      workspace_id = "wrkspc_test"
    }
  }
}
`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			resource.Test(t, resource.TestCase{
				IsUnitTest:               true,
				TerraformVersionChecks:   testAIProviderTerraformVersionChecks(),
				ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
				Steps: []resource.TestStep{
					{
						Config:      testAIProviderValidationConfig(tc.body),
						ExpectError: regexp.MustCompile(tc.wantError),
					},
				},
			})
		})
	}
}

func testAIProviderValidationConfig(body string) string {
	return testAIProviderValidationConfigWithURL("http://127.0.0.1", body)
}

func testAIProviderValidationConfigWithURL(url, body string) string {
	return `provider "coderd" {
  url   = "` + url + `"
  token = "test-token"
}

` + body
}

func TestAIProviderResourceValidationDefersUnknownSettingsConfig(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		body      string
		variables config.Variables
	}{
		"base url": {
			body: `variable "base_url" {
  type = string
}

resource "coderd_ai_provider" "test" {
  type     = "bedrock"
  name     = "bedrock-test"
  base_url = var.base_url

  settings = {
    bedrock = {
      model            = "anthropic.claude-3-5-sonnet-20241022-v2:0"
      small_fast_model = "anthropic.claude-3-5-haiku-20241022-v1:0"
    }
  }
}
`,
			variables: config.Variables{
				"base_url": config.StringVariable("https://bedrock-runtime.us-east-1.amazonaws.com"),
			},
		},
		"credentials": {
			body: `variable "access_key" {
  type = string
}

variable "secret" {
  type = string
}

resource "coderd_ai_provider" "test" {
  type     = "bedrock"
  name     = "bedrock-test"
  base_url = "https://example.com"

  settings = {
    bedrock = {
      access_key_wo          = var.access_key
      access_key_secret_wo   = var.secret
      credentials_wo_version = 1
      model                  = "anthropic.claude-3-5-sonnet-20241022-v2:0"
      small_fast_model       = "anthropic.claude-3-5-haiku-20241022-v1:0"
    }
  }
}
`,
			variables: config.Variables{
				"access_key": config.StringVariable("AKIATEST"),
				"secret":     config.StringVariable("secret"),
			},
		},
		"region": {
			body: `variable "region" {
  type = string
}

resource "coderd_ai_provider" "test" {
  type     = "bedrock"
  name     = "bedrock-test"
  base_url = "https://example.com"

  settings = {
    bedrock = {
      region           = var.region
      model            = "anthropic.claude-3-5-sonnet-20241022-v2:0"
      small_fast_model = "anthropic.claude-3-5-haiku-20241022-v1:0"
    }
  }
}
`,
			variables: config.Variables{
				"region": config.StringVariable("us-east-1"),
			},
		},
		"name": {
			body: `variable "name" {
  type = string
}

resource "coderd_ai_provider" "test" {
  type     = "openai"
  name     = var.name
  base_url = "https://api.openai.com/v1"
}
`,
			variables: config.Variables{
				"name": config.StringVariable("openai-test"),
			},
		},
		"type": {
			body: `variable "type" {
  type = string
}

resource "coderd_ai_provider" "test" {
  type     = var.type
  name     = "bedrock-test"
  base_url = "https://example.com"

  settings = {
    bedrock = {
      region           = "us-east-1"
      model            = "anthropic.claude-3-5-sonnet-20241022-v2:0"
      small_fast_model = "anthropic.claude-3-5-haiku-20241022-v1:0"
    }
  }
}
`,
			variables: config.Variables{
				"type": config.StringVariable("bedrock"),
			},
		},
		"settings object": {
			body: `variable "settings" {
  type = object({
    bedrock = object({
      region           = optional(string)
      model            = optional(string)
      small_fast_model = optional(string)
    })
  })
}

resource "coderd_ai_provider" "test" {
  type     = "bedrock"
  name     = "bedrock-test"
  base_url = "https://example.com"

  settings = var.settings
}
`,
			variables: config.Variables{
				"settings": config.ObjectVariable(map[string]config.Variable{
					"bedrock": config.ObjectVariable(map[string]config.Variable{
						"region":           config.StringVariable("us-east-1"),
						"model":            config.StringVariable("anthropic.claude-3-5-sonnet-20241022-v2:0"),
						"small_fast_model": config.StringVariable("anthropic.claude-3-5-haiku-20241022-v1:0"),
					}),
				}),
			},
		},
		"bedrock object": {
			body: `variable "bedrock" {
  type = object({
    region           = optional(string)
    model            = optional(string)
    small_fast_model = optional(string)
  })
}

resource "coderd_ai_provider" "test" {
  type     = "bedrock"
  name     = "bedrock-test"
  base_url = "https://example.com"

  settings = {
    bedrock = var.bedrock
  }
}
`,
			variables: config.Variables{
				"bedrock": config.ObjectVariable(map[string]config.Variable{
					"region":           config.StringVariable("us-east-1"),
					"model":            config.StringVariable("anthropic.claude-3-5-sonnet-20241022-v2:0"),
					"small_fast_model": config.StringVariable("anthropic.claude-3-5-haiku-20241022-v1:0"),
				}),
			},
		},
		// Unlike a variable, this is still unknown when the plan is made.
		"computed bedrock object": {
			body: `resource "terraform_data" "bedrock" {
  input = {
    region           = "us-east-1"
    model            = "anthropic.claude-3-5-sonnet-20241022-v2:0"
    small_fast_model = "anthropic.claude-3-5-haiku-20241022-v1:0"
  }
}

resource "coderd_ai_provider" "test" {
  type     = "bedrock"
  name     = "bedrock-test"
  base_url = "https://example.com"

  settings = {
    bedrock = terraform_data.bedrock.output
  }
}
`,
		},
		"claude platform object": {
			body: `variable "claude_platform_aws" {
  type = object({
    region       = string
    workspace_id = string
  })
}

resource "coderd_ai_provider" "test" {
  type     = "anthropic"
  name     = "claude-platform"
  base_url = "https://api.anthropic.com"
  settings = {
    claude_platform_aws = var.claude_platform_aws
  }
}
`,
			variables: config.Variables{
				"claude_platform_aws": config.ObjectVariable(map[string]config.Variable{
					"region":       config.StringVariable("us-east-1"),
					"workspace_id": config.StringVariable("wrkspc_test"),
				}),
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			// PlanOnly reaches provider Configure(), which fetches the current user
			// and entitlements, so use a mock server instead of an unreachable URL.
			srv := newMockServer(nil)
			defer srv.Close()

			resource.Test(t, resource.TestCase{
				IsUnitTest:               true,
				TerraformVersionChecks:   testAIProviderTerraformVersionChecks(),
				ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
				Steps: []resource.TestStep{
					{
						// Required variables are unknown during ValidateResourceConfig,
						// even though ConfigVariables supplies concrete plan values.
						Config:          testAIProviderValidationConfigWithURL(srv.URL, tc.body),
						ConfigVariables: tc.variables,
						PlanOnly:        true,
						// PlanOnly expects an empty plan unless this is set.
						ExpectNonEmptyPlan: true,
					},
				},
			})
		})
	}
}

func TestAIProviderCreateRequestBedrockWithoutCredentials(t *testing.T) {
	t.Parallel()

	plan := AIProviderResourceModel{
		Type:        types.StringValue(string(codersdk.AIProviderTypeBedrock)),
		Name:        types.StringValue("aws-bedrock"),
		DisplayName: types.StringUnknown(),
		Enabled:     types.BoolValue(true),
		BaseURL:     types.StringValue("https://bedrock-runtime.us-east-1.amazonaws.com"),
		Settings: &AIProviderSettingsModel{Bedrock: &AIProviderBedrockSettingsModel{
			Region:         types.StringUnknown(),
			Model:          types.StringValue("anthropic.claude-3-5-sonnet-20241022-v2:0"),
			SmallFastModel: types.StringValue("anthropic.claude-3-5-haiku-20241022-v1:0"),
			RoleARN:        types.StringValue("arn:aws:iam::123456789012:role/bedrock-access"),
			ExternalID:     types.StringValue("stored-external-id"),
		}},
	}
	// Copy the nested Bedrock value so mutating config doesn't alias plan's
	// pointer; plan keeps its unknown region while config supplies a null one.
	config := plan
	config.DisplayName = types.StringNull()
	configBedrock := *plan.Settings.Bedrock
	configBedrock.Region = types.StringNull()
	config.Settings = &AIProviderSettingsModel{Bedrock: &configBedrock}

	var diags diag.Diagnostics
	req := plan.createRequest(config, &diags)
	require.False(t, diags.HasError(), diags.Errors())
	require.Empty(t, req.APIKeys)
	require.NotNil(t, req.Settings.Bedrock)
	require.Equal(t, "us-east-1", req.Settings.Bedrock.Region)
	require.Equal(t, "arn:aws:iam::123456789012:role/bedrock-access", req.Settings.Bedrock.RoleARN)
	require.Empty(t, req.Settings.Bedrock.ExternalID, "external_id is server-generated and must not be sent")
	require.Nil(t, req.Settings.Bedrock.AccessKey)
	require.Nil(t, req.Settings.Bedrock.AccessKeySecret)
}

func TestAIProviderCreateRequestEmptyAPIKey(t *testing.T) {
	t.Parallel()

	plan := AIProviderResourceModel{
		Type:            types.StringValue(string(codersdk.AIProviderTypeOpenAI)),
		Name:            types.StringValue("openai"),
		Enabled:         types.BoolValue(true),
		BaseURL:         types.StringValue("https://api.openai.com/v1"),
		APIKeyWOVersion: types.Int64Value(1),
	}
	config := plan
	config.APIKeyWO = types.StringValue("")

	var diags diag.Diagnostics
	req := plan.createRequest(config, &diags)
	require.False(t, diags.HasError(), diags.Errors())
	require.Empty(t, req.APIKeys)
	require.Empty(t, req.Validate())
}

func TestAIProviderCreateRequestBedrockMantleProtocol(t *testing.T) {
	t.Parallel()

	plan := AIProviderResourceModel{
		Type:        types.StringValue(string(codersdk.AIProviderTypeBedrock)),
		Name:        types.StringValue("bedrock-mantle"),
		DisplayName: types.StringValue("Bedrock Mantle us-east-1"),
		Enabled:     types.BoolValue(true),
		BaseURL:     types.StringValue("https://bedrock-mantle.us-east-1.api.aws/anthropic"),
		Settings: &AIProviderSettingsModel{Bedrock: &AIProviderBedrockSettingsModel{
			Region:   types.StringValue("us-east-1"),
			Protocol: types.StringValue(string(codersdk.AIProviderBedrockProtocolMantle)),
		}},
	}
	config := plan

	var diags diag.Diagnostics
	req := plan.createRequest(config, &diags)
	require.False(t, diags.HasError(), diags.Errors())
	require.NotNil(t, req.Settings.Bedrock)
	require.Equal(t, "us-east-1", req.Settings.Bedrock.Region)
	require.Equal(t, codersdk.AIProviderBedrockProtocolMantle, req.Settings.Bedrock.Protocol, "mantle must be sent to the Coder API")
}

func TestAIProviderUpdateRequestAPIKeyRotation(t *testing.T) {
	t.Parallel()

	state := AIProviderResourceModel{
		DisplayName:     types.StringValue("OpenAI"),
		Enabled:         types.BoolValue(true),
		BaseURL:         types.StringValue("https://api.openai.com/v1"),
		APIKeyWOVersion: types.Int64Value(1),
	}

	t.Run("version unchanged", func(t *testing.T) {
		unchanged := state
		var diags diag.Diagnostics
		patch := unchanged.updateRequest(state, unchanged, &diags)
		require.False(t, diags.HasError(), diags.Errors())
		require.Nil(t, patch.APIKeys)
	})

	t.Run("version bumped", func(t *testing.T) {
		plan := state
		plan.APIKeyWOVersion = types.Int64Value(2)
		config := plan
		config.APIKeyWO = types.StringValue("sk-rotated")

		var diags diag.Diagnostics
		patch := plan.updateRequest(state, config, &diags)
		require.False(t, diags.HasError(), diags.Errors())
		require.NotNil(t, patch.APIKeys)
		require.Len(t, *patch.APIKeys, 1)
		require.Nil(t, (*patch.APIKeys)[0].ID)
		require.Equal(t, "sk-rotated", *(*patch.APIKeys)[0].APIKey)
	})

	t.Run("version removed", func(t *testing.T) {
		removed := state
		removed.APIKeyWOVersion = types.Int64Null()
		var diags diag.Diagnostics
		patch := removed.updateRequest(state, removed, &diags)
		require.False(t, diags.HasError(), diags.Errors())
		require.Nil(t, patch.APIKeys)
	})

	t.Run("version bumped without key", func(t *testing.T) {
		bumpedNoKey := state
		bumpedNoKey.APIKeyWOVersion = types.Int64Value(2)
		var diags diag.Diagnostics
		patch := bumpedNoKey.updateRequest(state, bumpedNoKey, &diags)
		require.True(t, diags.HasError())
		require.Contains(t, diags.Errors()[0].Summary(), "Missing API Key")
		require.Nil(t, patch.APIKeys)
	})
}

func TestAIProviderModifyPlanAPIKey(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	r := &AIProviderResource{}
	model := func(version types.Int64, key types.String) *AIProviderResourceModel {
		return &AIProviderResourceModel{
			Type:            types.StringValue("openai"),
			Name:            types.StringValue("openai"),
			BaseURL:         types.StringValue("https://api.openai.com/v1"),
			APIKeyWOVersion: version,
			APIKeyWO:        key,
		}
	}
	prior := model(types.Int64Value(1), types.StringNull())

	for _, tc := range []struct {
		name            string
		state           *AIProviderResourceModel
		config          *AIProviderResourceModel
		unknownSettings bool
		wantErrors      []string
		wantWarnings    []string
	}{
		{name: "version bumped without key", state: prior, config: model(types.Int64Value(2), types.StringNull()), wantErrors: []string{"Missing API Key"}},
		{name: "version bumped with empty key", state: prior, config: model(types.Int64Value(2), types.StringValue("")), wantWarnings: []string{"Deleting Stored API Key"}},
		{name: "version bumped with key", state: prior, config: model(types.Int64Value(2), types.StringValue("sk-rotated"))},
		{name: "version unchanged without key", state: prior, config: model(types.Int64Value(1), types.StringNull())},
		{name: "version unknown without key", state: prior, config: model(types.Int64Unknown(), types.StringNull())},
		{name: "version bumped with unknown key", state: prior, config: model(types.Int64Value(2), types.StringUnknown())},
		{name: "create with empty key", config: model(types.Int64Value(1), types.StringValue(""))},
		{name: "version bumped without key, settings unknown", state: prior, config: model(types.Int64Value(2), types.StringNull()), unknownSettings: true, wantErrors: []string{"Missing API Key"}},
		{name: "version bumped with empty key, settings unknown", state: prior, config: model(types.Int64Value(2), types.StringValue("")), unknownSettings: true, wantWarnings: []string{"Deleting Stored API Key"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Write-only values are null in the plan; ModifyPlan must read them from config.
			planned := *tc.config
			planned.APIKeyWO = types.StringNull()
			req := aiProviderModifyPlanRequest(t, tc.config, &planned, tc.state)
			if tc.unknownSettings {
				req.Config.Raw = aiProviderUnknownSettingsVariant(t, req.Config.Raw)
				req.Plan.Raw = aiProviderUnknownSettingsVariant(t, req.Plan.Raw)
			}
			resp := &fwresource.ModifyPlanResponse{Plan: req.Plan}
			r.ModifyPlan(ctx, req, resp)

			var errs, warnings []string
			for _, d := range resp.Diagnostics.Errors() {
				errs = append(errs, d.Summary())
			}
			for _, d := range resp.Diagnostics.Warnings() {
				warnings = append(warnings, d.Summary())
			}
			require.Equal(t, tc.wantErrors, errs)
			require.Equal(t, append([]string{"Experimental Resource"}, tc.wantWarnings...), warnings)
		})
	}
}

// aiProviderModifyPlanRequest builds a ModifyPlan request from models. A nil
// state is a create.
func aiProviderModifyPlanRequest(t *testing.T, config, plan, state *AIProviderResourceModel) fwresource.ModifyPlanRequest {
	t.Helper()

	ctx := t.Context()
	schemaResp := &fwresource.SchemaResponse{}
	(&AIProviderResource{}).Schema(ctx, fwresource.SchemaRequest{}, schemaResp)
	require.Empty(t, schemaResp.Diagnostics)
	s := schemaResp.Schema
	raw := func(m *AIProviderResourceModel) tftypes.Value {
		state := tfsdk.State{Schema: s, Raw: tftypes.NewValue(s.Type().TerraformType(ctx), nil)}
		if m != nil {
			require.Empty(t, state.Set(ctx, m))
		}
		return state.Raw
	}
	return fwresource.ModifyPlanRequest{
		Config: tfsdk.Config{Schema: s, Raw: raw(config)},
		Plan:   tfsdk.Plan{Schema: s, Raw: raw(plan)},
		State:  tfsdk.State{Schema: s, Raw: raw(state)},
	}
}

// aiProviderUnknownSettingsVariant returns raw with
// settings.claude_platform_aws unknown, as Terraform plans a variant object
// that refers to a value known only after apply.
func aiProviderUnknownSettingsVariant(t *testing.T, raw tftypes.Value) tftypes.Value {
	t.Helper()

	settings := tftypes.NewAttributePath().WithAttributeName("settings")
	out, err := tftypes.Transform(raw, func(p *tftypes.AttributePath, v tftypes.Value) (tftypes.Value, error) {
		settingsType, ok := v.Type().(tftypes.Object)
		if !ok || !p.Equal(settings) {
			return v, nil
		}
		return tftypes.NewValue(settingsType, map[string]tftypes.Value{
			"bedrock":             tftypes.NewValue(settingsType.AttributeTypes["bedrock"], nil),
			"claude_platform_aws": tftypes.NewValue(settingsType.AttributeTypes["claude_platform_aws"], tftypes.UnknownValue),
		}), nil
	})
	require.NoError(t, err)
	return out
}

func TestAIProviderBedrockModelsLeftOut(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	r := &AIProviderResource{}
	bedrock := func(displayName string, protocol, model types.String) *AIProviderResourceModel {
		return &AIProviderResourceModel{
			Type:        types.StringValue("bedrock"),
			Name:        types.StringValue("bedrock"),
			DisplayName: types.StringValue(displayName),
			BaseURL:     types.StringValue("https://bedrock-runtime.us-east-1.amazonaws.com"),
			Settings: &AIProviderSettingsModel{Bedrock: &AIProviderBedrockSettingsModel{
				Region:         types.StringValue("us-east-1"),
				Protocol:       protocol,
				Model:          model,
				SmallFastModel: model,
			}},
		}
	}
	none, mantle, stored := types.StringNull(), types.StringValue("mantle"), types.StringValue("stored-model")
	bothMissing := []string{
		"model is required for the invoke-model protocol",
		"small_fast_model is required for the invoke-model protocol",
	}

	for _, tc := range []struct {
		name   string
		state  *AIProviderResourceModel
		config *AIProviderResourceModel
		// plan is the config when nil. Terraform plans a model the config
		// leaves out as the stored one.
		plan       *AIProviderResourceModel
		wantErrors []string
	}{
		{name: "create", config: bedrock("A", none, none), wantErrors: bothMissing},
		{name: "create on mantle", config: bedrock("A", mantle, none)},
		{name: "existing provider", state: bedrock("A", none, stored), config: bedrock("B", none, none), plan: bedrock("B", none, stored)},
		{name: "mantle switched to invoke-model", state: bedrock("A", mantle, none), config: bedrock("A", none, none), wantErrors: bothMissing},
		{name: "no stored models, nothing changes", state: bedrock("A", none, none), config: bedrock("A", none, none)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan := tc.plan
			if plan == nil {
				plan = tc.config
			}
			req := aiProviderModifyPlanRequest(t, tc.config, plan, tc.state)

			// Validation cannot tell a create from an existing provider, so
			// only the plan may report the models.
			validated := &fwresource.ValidateConfigResponse{}
			r.ValidateConfig(ctx, fwresource.ValidateConfigRequest{Config: req.Config}, validated)
			require.Empty(t, validated.Diagnostics.Errors())

			resp := &fwresource.ModifyPlanResponse{Plan: req.Plan}
			r.ModifyPlan(ctx, req, resp)
			var errs []string
			for _, d := range resp.Diagnostics.Errors() {
				errs = append(errs, d.Detail())
			}
			require.Equal(t, tc.wantErrors, errs)
		})
	}
}

func TestAIProviderBedrockProtocolReportedOnce(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	config := &AIProviderResourceModel{
		Type:    types.StringValue("bedrock"),
		Name:    types.StringValue("bedrock"),
		BaseURL: types.StringValue("https://bedrock-runtime.us-east-1.amazonaws.com"),
		Settings: &AIProviderSettingsModel{Bedrock: &AIProviderBedrockSettingsModel{
			Region:   types.StringValue("us-east-1"),
			Protocol: types.StringValue("bogus"),
		}},
	}
	req := aiProviderModifyPlanRequest(t, config, config, nil)

	// The schema validator on protocol reports the value, so the resource
	// must not report it a second time.
	resp := &fwresource.ValidateConfigResponse{}
	(&AIProviderResource{}).ValidateConfig(ctx, fwresource.ValidateConfigRequest{Config: req.Config}, resp)
	require.Empty(t, resp.Diagnostics.Errors())
}

func TestAIProviderSDKErrorPaths(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	model := func(providerType string, settings *AIProviderSettingsModel) *AIProviderResourceModel {
		return &AIProviderResourceModel{
			Type: types.StringValue(providerType),
			Name: types.StringValue("test"),
			// Not a canonical Bedrock URL, so no region is derived from it.
			BaseURL:  types.StringValue("https://bedrock-mantle.us-east-1.api.aws/anthropic"),
			Settings: settings,
		}
	}
	bedrock := func(settings AIProviderBedrockSettingsModel) *AIProviderResourceModel {
		return model("bedrock", &AIProviderSettingsModel{Bedrock: &settings})
	}
	region, version := types.StringValue("us-east-1"), types.Int64Value(1)

	for _, tc := range []struct {
		name      string
		config    *AIProviderResourceModel
		wantPaths []string
	}{
		{
			name:      "bedrock setting",
			config:    bedrock(AIProviderBedrockSettingsModel{Region: region, RoleARN: types.StringValue("not-an-arn")}),
			wantPaths: []string{"settings.bedrock.role_arn"},
		},
		{
			name:      "bedrock region left out on mantle",
			config:    bedrock(AIProviderBedrockSettingsModel{Protocol: types.StringValue("mantle")}),
			wantPaths: []string{"settings.bedrock", "settings.bedrock.region"},
		},
		{
			name:      "bedrock access key empty",
			config:    bedrock(AIProviderBedrockSettingsModel{Region: region, AccessKeyWO: types.StringValue(""), AccessKeySecretWO: types.StringValue("secret"), CredentialsWOVersion: version}),
			wantPaths: []string{"settings.bedrock.access_key_wo"},
		},
		{
			name:      "bedrock secret empty",
			config:    bedrock(AIProviderBedrockSettingsModel{Region: region, AccessKeyWO: types.StringValue("AKIATEST"), AccessKeySecretWO: types.StringValue(""), CredentialsWOVersion: version}),
			wantPaths: []string{"settings.bedrock.access_key_secret_wo"},
		},
		{
			name: "claude platform setting",
			config: model("anthropic", &AIProviderSettingsModel{ClaudePlatformAWS: &AIProviderClaudePlatformAWSSettingsModel{
				Region:      types.StringValue(""),
				WorkspaceID: types.StringValue("wrkspc_test"),
			}}),
			wantPaths: []string{"settings.claude_platform_aws.region"},
		},
		{
			name:      "bedrock without settings",
			config:    model("bedrock", nil),
			wantPaths: []string{"settings"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := aiProviderModifyPlanRequest(t, tc.config, tc.config, nil)
			resp := &fwresource.ValidateConfigResponse{}
			(&AIProviderResource{}).ValidateConfig(ctx, fwresource.ValidateConfigRequest{Config: req.Config}, resp)

			var paths []string
			for _, d := range resp.Diagnostics.Errors() {
				withPath, ok := d.(diag.DiagnosticWithPath)
				require.True(t, ok, d.Summary())
				paths = append(paths, withPath.Path().String())
			}
			require.Equal(t, tc.wantPaths, paths)
		})
	}
}

func TestAIProviderModifyPlanBedrockCredentials(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	r := &AIProviderResource{}
	model := func(version types.Int64, credential types.String) *AIProviderResourceModel {
		return &AIProviderResourceModel{
			Type:    types.StringValue("bedrock"),
			Name:    types.StringValue("bedrock"),
			BaseURL: types.StringValue("https://bedrock-runtime.us-east-1.amazonaws.com"),
			Settings: &AIProviderSettingsModel{Bedrock: &AIProviderBedrockSettingsModel{
				Region:               types.StringValue("us-east-1"),
				Model:                types.StringValue("model"),
				SmallFastModel:       types.StringValue("small-fast-model"),
				AccessKeyWO:          credential,
				AccessKeySecretWO:    credential,
				CredentialsWOVersion: version,
			}},
		}
	}
	prior := model(types.Int64Value(1), types.StringNull())

	for _, tc := range []struct {
		name       string
		version    types.Int64
		credential types.String
		wantErrors []string
	}{
		{name: "version bumped without credentials", version: types.Int64Value(2), credential: types.StringNull(), wantErrors: []string{"Missing Bedrock Credentials"}},
		{name: "version bumped with unknown credentials", version: types.Int64Value(2), credential: types.StringUnknown()},
		{name: "version unknown without credentials", version: types.Int64Unknown(), credential: types.StringNull()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Write-only values are null in the plan.
			req := aiProviderModifyPlanRequest(t, model(tc.version, tc.credential), model(tc.version, types.StringNull()), prior)
			resp := &fwresource.ModifyPlanResponse{Plan: req.Plan}
			r.ModifyPlan(ctx, req, resp)

			var errs []string
			for _, d := range resp.Diagnostics.Errors() {
				errs = append(errs, d.Summary())
			}
			require.Equal(t, tc.wantErrors, errs)
		})
	}
}

func TestAIProviderUpdateRotatesBedrockCredentials(t *testing.T) {
	t.Parallel()

	state := AIProviderResourceModel{
		Type:    types.StringValue(string(codersdk.AIProviderTypeBedrock)),
		Enabled: types.BoolValue(true),
		BaseURL: types.StringValue("https://bedrock-runtime.us-east-1.amazonaws.com"),
		Settings: &AIProviderSettingsModel{Bedrock: &AIProviderBedrockSettingsModel{
			Region:               types.StringValue("us-east-1"),
			CredentialsWOVersion: types.Int64Value(1),
		}},
	}
	plan := AIProviderResourceModel{
		Type:    state.Type,
		Enabled: state.Enabled,
		BaseURL: state.BaseURL,
		Settings: &AIProviderSettingsModel{Bedrock: &AIProviderBedrockSettingsModel{
			Region:               types.StringValue("us-east-1"),
			ExternalID:           types.StringValue("stored-external-id"),
			CredentialsWOVersion: types.Int64Value(2),
		}},
	}
	// Distinct non-empty values so a swapped key/secret assignment fails.
	config := plan
	config.Settings = &AIProviderSettingsModel{Bedrock: &AIProviderBedrockSettingsModel{
		Region:               types.StringValue("us-east-1"),
		AccessKeyWO:          types.StringValue("AKIANEWKEY"),
		AccessKeySecretWO:    types.StringValue("newsecretvalue"),
		CredentialsWOVersion: types.Int64Value(2),
	}}

	var diags diag.Diagnostics
	patch := plan.updateRequest(state, config, &diags)
	require.False(t, diags.HasError(), diags.Errors())
	require.NotNil(t, patch.Settings)
	require.NotNil(t, patch.Settings.Bedrock)
	require.NotNil(t, patch.Settings.Bedrock.AccessKey)
	require.NotNil(t, patch.Settings.Bedrock.AccessKeySecret)
	require.Equal(t, "AKIANEWKEY", *patch.Settings.Bedrock.AccessKey)
	require.Equal(t, "newsecretvalue", *patch.Settings.Bedrock.AccessKeySecret)
	require.Empty(t, patch.Settings.Bedrock.ExternalID, "external_id is server-generated and must not be sent")
}

func TestAIProviderUpdatePreservesBedrockCredentialsWhenVersionRemoved(t *testing.T) {
	t.Parallel()

	state := AIProviderResourceModel{
		Type:    types.StringValue(string(codersdk.AIProviderTypeBedrock)),
		Enabled: types.BoolValue(true),
		BaseURL: types.StringValue("https://bedrock-runtime.us-east-1.amazonaws.com"),
		Settings: &AIProviderSettingsModel{Bedrock: &AIProviderBedrockSettingsModel{
			Region:               types.StringValue("us-east-1"),
			CredentialsWOVersion: types.Int64Value(1),
		}},
	}
	// The operator removes credentials_wo_version with credentials absent. This
	// must mean "stop managing / preserve", not "demand credentials forever".
	plan := AIProviderResourceModel{
		Type:    state.Type,
		Enabled: state.Enabled,
		BaseURL: state.BaseURL,
		Settings: &AIProviderSettingsModel{Bedrock: &AIProviderBedrockSettingsModel{
			Region:               types.StringValue("us-east-1"),
			CredentialsWOVersion: types.Int64Null(),
		}},
	}
	config := plan

	var diags diag.Diagnostics
	patch := plan.updateRequest(state, config, &diags)
	require.False(t, diags.HasError(), diags.Errors())
	require.NotNil(t, patch.Settings)
	require.NotNil(t, patch.Settings.Bedrock)
	// Credentials are preserved server-side: no credential pointers are sent.
	require.Nil(t, patch.Settings.Bedrock.AccessKey)
	require.Nil(t, patch.Settings.Bedrock.AccessKeySecret)
}

// aiProviderPlanWithRoleARN builds a plan with only settings.bedrock.role_arn set.
func aiProviderPlanWithRoleARN(t *testing.T, roleARN tftypes.Value) tfsdk.Plan {
	t.Helper()
	ctx := t.Context()
	schemaResp := &fwresource.SchemaResponse{}
	(&AIProviderResource{}).Schema(ctx, fwresource.SchemaRequest{}, schemaResp)
	require.Empty(t, schemaResp.Diagnostics)

	objType, ok := schemaResp.Schema.Type().TerraformType(ctx).(tftypes.Object)
	require.True(t, ok)
	settingsType, ok := objType.AttributeTypes["settings"].(tftypes.Object)
	require.True(t, ok)
	bedrockType, ok := settingsType.AttributeTypes["bedrock"].(tftypes.Object)
	require.True(t, ok)

	bedrockVals := map[string]tftypes.Value{}
	for name, attrType := range bedrockType.AttributeTypes {
		bedrockVals[name] = tftypes.NewValue(attrType, nil)
	}
	bedrockVals["role_arn"] = roleARN
	rootVals := map[string]tftypes.Value{}
	for name, attrType := range objType.AttributeTypes {
		rootVals[name] = tftypes.NewValue(attrType, nil)
	}
	settingsVals := map[string]tftypes.Value{}
	for name, attrType := range settingsType.AttributeTypes {
		settingsVals[name] = tftypes.NewValue(attrType, nil)
	}
	settingsVals["bedrock"] = tftypes.NewValue(bedrockType, bedrockVals)
	rootVals["settings"] = tftypes.NewValue(settingsType, settingsVals)
	return tfsdk.Plan{Schema: schemaResp.Schema, Raw: tftypes.NewValue(objType, rootVals)}
}

func TestBedrockExternalIDPlanModifier(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		state    types.String
		roleARN  tftypes.Value
		planSeed types.String
		want     types.String
	}{
		"preserves stored value":                             {types.StringValue("stored-external-id"), tftypes.NewValue(tftypes.String, "arn:aws:iam::123456789012:role/other"), types.StringUnknown(), types.StringValue("stored-external-id")},
		"preserved after role_arn clear":                     {types.StringValue("stored-external-id"), tftypes.NewValue(tftypes.String, nil), types.StringUnknown(), types.StringValue("stored-external-id")},
		"unknown when role_arn set":                          {types.StringNull(), tftypes.NewValue(tftypes.String, "arn:aws:iam::123456789012:role/bedrock"), types.StringUnknown(), types.StringUnknown()},
		"unknown when role_arn unknown":                      {types.StringNull(), tftypes.NewValue(tftypes.String, tftypes.UnknownValue), types.StringUnknown(), types.StringUnknown()},
		"null when role_arn null":                            {types.StringNull(), tftypes.NewValue(tftypes.String, nil), types.StringUnknown(), types.StringNull()},
		"null when role_arn empty":                           {types.StringNull(), tftypes.NewValue(tftypes.String, ""), types.StringUnknown(), types.StringNull()},
		"stable null on no-op plan (no external_id support)": {types.StringNull(), tftypes.NewValue(tftypes.String, "arn:aws:iam::123456789012:role/bedrock"), types.StringNull(), types.StringNull()},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			req := planmodifier.StringRequest{
				Path:        path.Root("settings").AtName("bedrock").AtName("external_id"),
				Plan:        aiProviderPlanWithRoleARN(t, tc.roleARN),
				ConfigValue: types.StringNull(),
				StateValue:  tc.state,
				PlanValue:   tc.planSeed,
			}
			resp := &planmodifier.StringResponse{PlanValue: req.PlanValue}
			bedrockExternalIDPlanModifier{}.PlanModifyString(t.Context(), req, resp)
			require.False(t, resp.Diagnostics.HasError(), resp.Diagnostics.Errors())
			require.Equal(t, tc.want, resp.PlanValue)
		})
	}
}

func TestParseBedrockRegionFromBaseURL(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		baseURL string
		want    string
	}{
		"canonical":         {"https://bedrock-runtime.us-east-1.amazonaws.com", "us-east-1"},
		"trailing slash":    {"https://bedrock-runtime.eu-west-1.amazonaws.com/", "eu-west-1"},
		"mixed case host":   {"https://Bedrock-Runtime.US-WEST-2.amazonaws.com", "us-west-2"},
		"surrounding space": {"  https://bedrock-runtime.ap-south-1.amazonaws.com  ", "ap-south-1"},
		"trailing path":     {"https://bedrock-runtime.us-east-1.amazonaws.com/foo", ""},
		"query string":      {"https://bedrock-runtime.us-east-1.amazonaws.com?x=1", ""},
		"port":              {"https://bedrock-runtime.us-east-1.amazonaws.com:443", ""},
		"non-bedrock host":  {"https://api.openai.com", ""},
		"empty":             {"", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, parseBedrockRegionFromBaseURL(tc.baseURL))
		})
	}
}

func TestAIProviderStateFromProviderMapsEmptyBedrockStringsToNull(t *testing.T) {
	t.Parallel()

	state := AIProviderResourceModel{}.stateFromProvider(codersdk.AIProvider{
		ID:      uuid.MustParse("11111111-2222-3333-4444-555555555555"),
		Type:    codersdk.AIProviderTypeBedrock,
		Name:    "agents-bedrock",
		BaseURL: "https://bedrock.us-east-2.amazonaws.com",
		Settings: codersdk.AIProviderSettings{Bedrock: &codersdk.AIProviderBedrockSettings{
			Region: "us-east-2",
			// Model, SmallFastModel, RoleARN left empty, as a legacy row returns.
		}},
	})

	require.NotNil(t, state.Settings)
	require.NotNil(t, state.Settings.Bedrock)
	b := state.Settings.Bedrock
	require.Equal(t, "us-east-2", b.Region.ValueString())
	require.True(t, b.Model.IsNull())
	require.True(t, b.SmallFastModel.IsNull())
	require.True(t, b.RoleARN.IsNull())
}

func TestAIProviderCheckIconDropped(t *testing.T) {
	t.Parallel()

	const icon = "/icon/openai.svg"
	for name, tc := range map[string]struct {
		plan      types.String
		response  string
		wantError bool
	}{
		"icon stripped by old server": {plan: types.StringValue(icon), response: "", wantError: true},
		"icon persisted":              {plan: types.StringValue(icon), response: icon},
		"icon not configured":         {plan: types.StringValue(""), response: ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var diags diag.Diagnostics
			checkIconDropped(AIProviderResourceModel{Icon: tc.plan}, codersdk.AIProvider{Icon: tc.response}, &diags)
			if tc.wantError {
				require.True(t, diags.HasError(), "expected a diagnostic")
				require.Contains(t, diags.Errors()[0].Summary(), "AI provider icon not supported by this Coder deployment")
			} else {
				require.False(t, diags.HasError(), diags.Errors())
			}
		})
	}
}

func TestAIProviderCheckBedrockRoleARNDropped(t *testing.T) {
	t.Parallel()

	const roleARN = "arn:aws:iam::123456789012:role/bedrock-access"
	configWithRoleARN := AIProviderResourceModel{
		Settings: &AIProviderSettingsModel{Bedrock: &AIProviderBedrockSettingsModel{
			RoleARN: types.StringValue(roleARN),
		}},
	}

	for name, tc := range map[string]struct {
		config    AIProviderResourceModel
		response  codersdk.AIProvider
		wantError bool
	}{
		"role_arn stripped by old server": {
			config: configWithRoleARN,
			response: codersdk.AIProvider{Settings: codersdk.AIProviderSettings{
				Bedrock: &codersdk.AIProviderBedrockSettings{Region: "us-east-1"},
			}},
			wantError: true,
		},
		"bedrock settings dropped entirely": {
			config:    configWithRoleARN,
			response:  codersdk.AIProvider{},
			wantError: true,
		},
		"role_arn persisted": {
			config: configWithRoleARN,
			response: codersdk.AIProvider{Settings: codersdk.AIProviderSettings{
				Bedrock: &codersdk.AIProviderBedrockSettings{RoleARN: roleARN},
			}},
			wantError: false,
		},
		"role_arn not configured (access-key auth)": {
			config: AIProviderResourceModel{
				Settings: &AIProviderSettingsModel{Bedrock: &AIProviderBedrockSettingsModel{
					RoleARN: types.StringNull(),
				}},
			},
			response: codersdk.AIProvider{Settings: codersdk.AIProviderSettings{
				Bedrock: &codersdk.AIProviderBedrockSettings{Region: "us-east-1"},
			}},
			wantError: false,
		},
		"no bedrock settings": {
			config:    AIProviderResourceModel{},
			response:  codersdk.AIProvider{},
			wantError: false,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var diags diag.Diagnostics
			checkBedrockRoleARNDropped(tc.config, tc.response, &diags)
			if tc.wantError {
				require.True(t, diags.HasError(), "expected a diagnostic")
				require.Contains(t, diags.Errors()[0].Summary(), "Bedrock role_arn not supported by this Coder deployment")
			} else {
				require.False(t, diags.HasError(), diags.Errors())
			}
		})
	}
}

func TestAIProviderCheckBedrockProtocolDropped(t *testing.T) {
	t.Parallel()

	configWithProtocol := AIProviderResourceModel{
		Settings: &AIProviderSettingsModel{Bedrock: &AIProviderBedrockSettingsModel{
			Protocol: types.StringValue(string(codersdk.AIProviderBedrockProtocolMantle)),
		}},
	}

	for name, tc := range map[string]struct {
		config    AIProviderResourceModel
		response  codersdk.AIProvider
		wantError bool
	}{
		"protocol stripped by old server": {
			config: configWithProtocol,
			response: codersdk.AIProvider{Settings: codersdk.AIProviderSettings{
				Bedrock: &codersdk.AIProviderBedrockSettings{Region: "us-east-1"},
			}},
			wantError: true,
		},
		"bedrock settings dropped entirely": {
			config:    configWithProtocol,
			response:  codersdk.AIProvider{},
			wantError: true,
		},
		"protocol persisted": {
			config: configWithProtocol,
			response: codersdk.AIProvider{Settings: codersdk.AIProviderSettings{
				Bedrock: &codersdk.AIProviderBedrockSettings{
					Region:   "us-east-1",
					Protocol: codersdk.AIProviderBedrockProtocolMantle,
				},
			}},
			wantError: false,
		},
		"invoke-model persisted": {
			config: AIProviderResourceModel{
				Settings: &AIProviderSettingsModel{Bedrock: &AIProviderBedrockSettingsModel{
					Protocol: types.StringValue(string(codersdk.AIProviderBedrockProtocolInvokeModel)),
				}},
			},
			response: codersdk.AIProvider{Settings: codersdk.AIProviderSettings{
				Bedrock: &codersdk.AIProviderBedrockSettings{
					Region:   "us-east-1",
					Protocol: codersdk.AIProviderBedrockProtocolInvokeModel,
				},
			}},
			wantError: false,
		},
		"invoke-model configured, server echoes empty (default)": {
			config: AIProviderResourceModel{
				Settings: &AIProviderSettingsModel{Bedrock: &AIProviderBedrockSettingsModel{
					Protocol: types.StringValue(string(codersdk.AIProviderBedrockProtocolInvokeModel)),
				}},
			},
			response: codersdk.AIProvider{Settings: codersdk.AIProviderSettings{
				Bedrock: &codersdk.AIProviderBedrockSettings{
					Region: "us-east-1",
					// Empty means the legacy invoke-model default (ResolvedProtocol).
				},
			}},
			wantError: false,
		},
		"protocol not configured": {
			config: AIProviderResourceModel{
				Settings: &AIProviderSettingsModel{Bedrock: &AIProviderBedrockSettingsModel{
					Protocol: types.StringNull(),
				}},
			},
			response: codersdk.AIProvider{Settings: codersdk.AIProviderSettings{
				Bedrock: &codersdk.AIProviderBedrockSettings{Region: "us-east-1"},
			}},
			wantError: false,
		},
		"no bedrock settings": {
			config:    AIProviderResourceModel{},
			response:  codersdk.AIProvider{},
			wantError: false,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var diags diag.Diagnostics
			checkBedrockProtocolDropped(tc.config, tc.response, &diags)
			if tc.wantError {
				require.True(t, diags.HasError(), "expected a diagnostic")
				require.Contains(t, diags.Errors()[0].Summary(), "Bedrock protocol not supported by this Coder deployment")
			} else {
				require.False(t, diags.HasError(), diags.Errors())
			}
		})
	}
}

func TestAIProviderCreateRequestClaudePlatformAWS(t *testing.T) {
	t.Parallel()

	plan := AIProviderResourceModel{
		Type:        types.StringValue(string(codersdk.AIProviderTypeAnthropic)),
		Name:        types.StringValue("claude-platform"),
		DisplayName: types.StringValue("Claude Platform"),
		Enabled:     types.BoolValue(true),
		BaseURL:     types.StringValue("https://api.anthropic.com"),
		Settings: &AIProviderSettingsModel{ClaudePlatformAWS: &AIProviderClaudePlatformAWSSettingsModel{
			Region:      types.StringValue("us-east-1"),
			WorkspaceID: types.StringValue("wrkspc_test"),
		}},
	}
	config := plan
	config.APIKeyWO = types.StringValue("sk-test")

	var diags diag.Diagnostics
	req := plan.createRequest(config, &diags)
	require.False(t, diags.HasError(), diags.Errors())
	require.Equal(t, codersdk.AIProviderTypeAnthropic, req.Type)
	require.Equal(t, []string{"sk-test"}, req.APIKeys, "Claude Platform for AWS accepts stored provider keys")
	require.Nil(t, req.Settings.Bedrock)
	require.Equal(t, &codersdk.AIProviderClaudePlatformAWSSettings{
		Region:      "us-east-1",
		WorkspaceID: "wrkspc_test",
	}, req.Settings.ClaudePlatformAWS)
}

func TestAIProviderUpdateRequestIcon(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		state, plan string
		want        *string
	}{
		"unchanged": {state: "/icon/openai.svg", plan: "/icon/openai.svg", want: nil},
		"changed":   {state: "/icon/openai.svg", plan: "/emojis/1f916.png", want: new("/emojis/1f916.png")},
		"cleared":   {state: "/icon/openai.svg", plan: "", want: new("")},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			state := AIProviderResourceModel{
				Type:        types.StringValue(string(codersdk.AIProviderTypeOpenAI)),
				DisplayName: types.StringValue("OpenAI"),
				Icon:        types.StringValue(tc.state),
				Enabled:     types.BoolValue(true),
				BaseURL:     types.StringValue("https://api.openai.com/v1"),
			}
			plan := state
			plan.Icon = types.StringValue(tc.plan)

			var diags diag.Diagnostics
			patch := plan.updateRequest(state, plan, &diags)
			require.False(t, diags.HasError(), diags.Errors())
			require.Equal(t, tc.want, patch.Icon)
		})
	}
}

func TestAIProviderUpdateRequestClaudePlatformAWS(t *testing.T) {
	t.Parallel()

	state := AIProviderResourceModel{
		Type:        types.StringValue(string(codersdk.AIProviderTypeAnthropic)),
		DisplayName: types.StringValue("Claude Platform"),
		Enabled:     types.BoolValue(true),
		BaseURL:     types.StringValue("https://api.anthropic.com"),
		Settings: &AIProviderSettingsModel{ClaudePlatformAWS: &AIProviderClaudePlatformAWSSettingsModel{
			Region:      types.StringValue("us-east-1"),
			WorkspaceID: types.StringValue("wrkspc_old"),
		}},
	}
	plan := state
	plan.DisplayName = types.StringValue("Claude Platform for AWS")
	plan.Settings = &AIProviderSettingsModel{ClaudePlatformAWS: &AIProviderClaudePlatformAWSSettingsModel{
		Region:      types.StringValue("eu-west-1"),
		WorkspaceID: types.StringValue("wrkspc_new"),
	}}

	var diags diag.Diagnostics
	patch := plan.updateRequest(state, plan, &diags)
	require.False(t, diags.HasError(), diags.Errors())
	require.NotNil(t, patch.DisplayName)
	require.NotNil(t, patch.Settings)
	require.Nil(t, patch.Settings.Bedrock)
	require.Equal(t, &codersdk.AIProviderClaudePlatformAWSSettings{
		Region:      "eu-west-1",
		WorkspaceID: "wrkspc_new",
	}, patch.Settings.ClaudePlatformAWS)
}

func TestAIProviderStateFromProviderMapsClaudePlatformAWS(t *testing.T) {
	t.Parallel()

	state := AIProviderResourceModel{}.stateFromProvider(codersdk.AIProvider{
		ID:      uuid.MustParse("11111111-2222-3333-4444-555555555555"),
		Type:    codersdk.AIProviderTypeAnthropic,
		Name:    "claude-platform",
		BaseURL: "https://aws-external-anthropic.us-east-1.api.aws",
		Settings: codersdk.AIProviderSettings{ClaudePlatformAWS: &codersdk.AIProviderClaudePlatformAWSSettings{
			Region:      "us-east-1",
			WorkspaceID: "wrkspc_test",
		}},
	})

	require.NotNil(t, state.Settings)
	require.NotNil(t, state.Settings.ClaudePlatformAWS)
	require.Equal(t, "us-east-1", state.Settings.ClaudePlatformAWS.Region.ValueString())
	require.Equal(t, "wrkspc_test", state.Settings.ClaudePlatformAWS.WorkspaceID.ValueString())
}

func TestAIProviderStateFromProviderRetainsProtocol(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		protocol codersdk.AIProviderBedrockProtocol
		want     types.String
	}{
		"mantle":                 {codersdk.AIProviderBedrockProtocolMantle, types.StringValue("mantle")},
		"invoke-model":           {codersdk.AIProviderBedrockProtocolInvokeModel, types.StringValue("invoke-model")},
		"empty resolves to null": {codersdk.AIProviderBedrockProtocol(""), types.StringNull()},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			state := AIProviderResourceModel{}.stateFromProvider(codersdk.AIProvider{
				ID:   uuid.MustParse("11111111-2222-3333-4444-555555555555"),
				Type: codersdk.AIProviderTypeBedrock,
				Name: "aws-bedrock",
				Settings: codersdk.AIProviderSettings{Bedrock: &codersdk.AIProviderBedrockSettings{
					Region:   "us-east-1",
					Protocol: tc.protocol,
				}},
			})

			require.NotNil(t, state.Settings)
			require.NotNil(t, state.Settings.Bedrock)
			require.Equal(t, tc.want, state.Settings.Bedrock.Protocol)
		})
	}
}
