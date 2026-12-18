# terraform-provider-coderd

## Project Overview

Terraform provider for managing a [Coder](https://coder.com) deployment (`registry.terraform.io/coder/coderd`). It wraps the Coder API via the `github.com/coder/coder/v2/codersdk` client.

- **Framework:** [terraform-plugin-framework](https://github.com/hashicorp/terraform-plugin-framework) (v1.x), **not** the legacy SDKv2. Use framework idioms (`schema.*Attribute`, `types.*`, validators, plan modifiers, `ResourceWithValidateConfig`).
- **Source of truth:** the Coder server. Prefer the SDK's request/response structs and its `Validate()` methods over reimplementing API rules locally. If `codersdk` doesn't export the rule, constant, or helper you need, export it in coder/coder and import it; a copy in the provider drifts. (#388, #400, #412)

## Essential commands

```bash
make build                 # CGO_ENABLED=0 go build .
make fmt                   # go fmt ./... && terraform fmt -recursive
make lint                  # golangci-lint run ./...
make gen                   # go generate ./... (regenerates docs/ from schema + examples/)
gofmt -l <files>           # check specific files are formatted

# Pure Go unit tests (helpers, UUID type, tf-vars parsing, wait-for-job) — no server, no TF_ACC:
go test ./internal/provider -run '^TestReconcileVersionIDs$' -count=1

# TestAcc* funcs are gated by TF_ACC=1 (each skips when it's unset). Schema/ValidateConfig
# ones still need the flag, but assert before Configure() so they need NO server:
TF_ACC=1 go test ./internal/provider -run '^TestAccUserResourceValidateConfig$' -count=1

# Full acceptance suite (TF_ACC=1 + a reachable Coder server/license). Avoid running all of it casually:
make testacc               # TF_ACC=1 go test ./... -timeout 120m

# One integration case. Needs Docker and CODER_ENTERPRISE_LICENSE (without it every case skips, so
# read the -v output), and uses the binary from `make build`. TF_ACC must be unset:
make build && go test ./integration -run 'TestIntegration/template-test' -count=1 -v
```

`make gen` requires `terraform` on PATH. The `//go:generate` directive must pass `--provider-name coderd`; otherwise `tfplugindocs` infers the name from the working-directory/branch and writes wrong doc paths.

## Adding a new resource

**Naming.** Terraform resource types are prefixed with the Coder feature area they belong to so related resources cluster together in configs and docs. Prefer an existing prefix over inventing a new one:

- `coderd_agents_*` — Coder Agents feature area (`coderd_agents_default_model`, `coderd_agents_mcp_server`, `coderd_agents_model`, `coderd_agents_skill`, `coderd_agents_system_prompt`).
- `coderd_organization_*` — organization-scoped settings (`coderd_organization_group_sync`, `coderd_organization_sync_settings`).
- `coderd_oauth2_*`, `coderd_workspace_*`, etc. follow the same rule.

The Go file, the `TypeName` (`req.ProviderTypeName + "_<name>"`), the `examples/resources/coderd_<name>/` directory, and the generated `docs/resources/<name>.md` must all use the same `<name>`. Rename all four together if you change it.

1. Create `internal/provider/<name>_resource.go` — model struct, `Schema`, `Configure`, CRUD, and validators (implement the framework `Resource` interface). Add an `id` only when Coder assigns the object one, not one that repeats other attributes (#452).
2. Register it by adding `New<Name>Resource` to the slice returned by `Resources(ctx)` in `internal/provider/provider.go`.
3. Add an example to `examples/resources/coderd_<name>/resource.tf` (plus `import.sh` if importable) — `docs/` is generated from these, so a missing example means missing/incorrect docs.
4. Implement `ResourceWithImportState` if the resource is importable, and document the import ID format (UUID vs name vs composite) in the example/schema.
5. Gate premium features behind a `Check<X>Entitlements(ctx, features)` helper (mirror `CheckGroupEntitlements`).
6. Add `internal/provider/<name>_resource_test.go` — a `newMockServer(...)` unit test plus a `TF_ACC=1` acceptance test (see Testing patterns).
7. Run the Definition of Done gate before finishing.

## Patterns

- **Secrets via write-only arguments (Terraform >= 1.11).** New secret-bearing attributes use `WriteOnly: true` + `Sensitive: true` paired with a normal `*_wo_version` trigger argument (bump the version to re-send). Read write-only values from `req.Config` only — never from `req.Plan` or state; the framework nullifies them in state regardless. Constraints: write-only attrs cannot be `Computed`; set attributes cannot be write-only or contain write-only descendants (use a map keyed by a local alias instead); a nested parent of a write-only child must not be `Computed`. A `*_wo_version` bump should resend the corresponding `*_wo` value; if the version changes and the write-only value is absent, return a diagnostic rather than sending an empty payload. Treat a null version as unmanaged/preserve unless there is an explicit clear mechanism.
- **Prefer built-in validators over hand-rolled checks.** Use `stringvalidator.{OneOf,LengthAtLeast,RegexMatches,AlsoRequires}`, `resourcevalidator.{RequiredTogether,Conflicting,ExactlyOneOf,...}`, and `path.MatchRoot(...).AtName(...)` expressions. Reserve `ValidateConfig` for conditional/cross-field rules built-ins can't express (e.g. discriminator-dependent requirements).
- **Fail at plan time, not apply time.** If an invariant is decidable from config + prior state, enforce it in a validator, `ValidateConfig`, or plan modifier instead of returning an error from `Create()`/`Update()` — a failed apply is strictly worse UX than a failed plan, and by then part of the config may already be applied. Even create-only rules ("required when creating") can be checked at plan time, since a plan modifier sees both `req.ConfigValue` and `req.State`. Return early, without erroring, while any needed input is unknown (see Anti-patterns). Give the `ExpectError` test step `PlanOnly: true`, so the test fails if the error only comes at apply. (#383)
- **Entitlements are cached and shared.** `Configure()` fetches `client.Entitlements()` once into `CoderdProviderData` (`Features()`/`SetFeatures()` are mutex-guarded). Gate premium features with a `Check<X>Entitlements(ctx, features)` helper that emits a clear diagnostic (mirror `CheckGroupEntitlements`). After a resource changes entitlements at apply time (license create/delete), it must re-fetch and `SetFeatures(...)` so later resources in the same apply see fresh flags. (#306)
- **Drift / external deletion.** `isNotFound` treats both HTTP 404 **and** the 400 `"must be an existing uuid or username"` as not-found. Coder *tombstones* some objects (a deleted user still returns from GET-by-ID), so detect deletion with a secondary lookup (e.g. by username) and `resp.State.RemoveResource(ctx)` rather than trusting GET-by-ID.
- **A 404 has three causes:** the object is gone, the route doesn't exist on an older Coder, or the token can read the object but not change it. Only a GET of that one object means "deleted"; on a 404 from a list or collection endpoint return an error, never `RemoveResource`. Name each possible cause in the diagnostic ("Group Not Found, Insufficient Permissions, or Unsupported Coder Version"). The 400 that `isNotFound` also accepts only comes from `{user}` routes; on every other route `isHTTPNotFound` is the same check. (#371, #422, #423, #453, #454)
- **"Unmanaged" via null.** A `null` block/attribute can mean "Terraform does not manage this facet" (e.g. `coderd_template.acl = null` skips ACL read/update, because the template ACL endpoints need a license). Don't synthesize remote values into state for unmanaged facets. If the facet must also import and refresh, and reading it needs no extra entitlement, make it `Optional`+`Computed` with `UseStateForUnknown` instead: omitted still means unmanaged, but state records the server value (`coderd_agents_model.acl`, `coderd_user.roles`). Its nested children must be `Computed` too (enforce presence with `IsRequired()`), or Terraform core plans the omitted parent as null and every plan shows other computed fields as unknown.
- **Use SDK pointer fields for optional updates** so an explicit `false`/zero is *sent* rather than omitted, and only send update requests when a value actually changed (avoid spurious PATCHes equal to the default or the server-computed value). Coder rejects some writes even when they change nothing, such as a roles PUT for the account that owns the provider's token, so an unconditional write in `Update` can fail an apply that had nothing to change. Build the PATCH from the fields that differ between plan and state (`AgentsModelResourceModel.updateRequest`), because resending the rest can overwrite a change made outside Terraform; when nothing differs, GET instead of sending an empty PATCH. Convert with `stringPtrOrNil`/`boolPtrOrNil`: `Value*Pointer()` turns an unknown into a pointer to the zero value, so an omitted `Optional`+`Computed` attribute is sent as `false`. (#371, #418, #448, #494)
- **Minimum Coder version.** A resource or attribute that needs a recent Coder gets one `<name>MinVersion` const (`templateAgentsAllowedMinVersion`) for its description, any version diagnostic, and the test skip; an `integration/` case that uses it sets `minVersion` to the same version with a `v` prefix. An attribute's description ends with "Requires a Coder deployment running vX.Y.Z or later."; a whole resource opens with the `~> **Warning**` banner the other resources have. Take the version from coder/coder's release branches, not `main`: what is only on `main` ships in the next release. The provider doesn't fetch the server version, so a plan-time version check is not required. If an older server drops the field instead of rejecting it, the user sees "inconsistent result after apply"; where it is cheap, compare the response with the plan and name the version (`checkIconDropped`). Don't do any of this for versions nobody still runs (v2.15). (#414, #422, #423, #447, #450)
- **Create that needs a second request** (an ACL write, an enable/disable PATCH). If the follow-up fails, still write the created object to state and return the error (the ACL write in `AgentsModelResource.Create`), so Terraform taints it; returning first orphans it in Coder. Don't add rollback, a create-disabled step, or a reordering: only a create API that takes the final value closes the window. (#477, #479)
- **A create that overwrites must say so.** With an upsert API and no prior state, Terraform shows no diff for what the first apply replaces. For a deployment-wide setting, warn in `ModifyPlan` on create for each attribute whose live value would change (`coderd_agents_system_prompt`). For a keyed object that already exists with other values, fail the plan and tell the user to import it (`coderd_ai_model_price`). (#399, #412, #445)
- **Model a collection as a set unless its order means something**, even when the server happens to keep the order. (#355, #438)
- **Descriptions say each thing once, in plain words.** Link the versionless Coder docs page instead of re-explaining the feature. Don't repeat a sentence between the resource, an attribute, and the example; don't describe what Terraform does anyway ("If omitted, Terraform does not change…"); state a limit without its reason ("`openai-compat` is not currently supported"). (#378, #399, #445, #448)

## Anti-patterns

- **Required ≠ known.** A `Required` attribute can still be **unknown** at validate/plan time when sourced from an input variable, module output, or computed reference. `ValidateConfig` and plan modifiers run during the validate walk where required vars are unknown. Always guard with `IsUnknown()` and **defer** (return without error) when a value you depend on is unknown — built-in validators already do this. In a function with several rules, defer rule by rule: skip the rules that read the unknown value and still run the others. A new attribute that a rule reads joins that rule's guard. The exception is a replace decision: plan the replace when the new value is unknown, as the stock `RequiresReplace` modifiers do. (#368, #408, #418, #422)
- **Don't decode unknown collections into native Go slices.** `ElementsAs` into `[]T` panics/errors on unknown sets/lists with "Received unknown value, however the target type cannot handle unknown values." Model such attributes as `types.Set`/`types.List` and only convert to `[]T` once `!IsUnknown() && !IsNull()`. (#305, #347, #362)
- **Don't rewrite whole nested collections in plan modifiers — it strips cty sensitivity marks.** `types.ListValueFrom(...)` reconstructs values and drops Terraform core's sensitivity marks, causing "Provider produced inconsistent final plan: inconsistent values for sensitive attribute". Write only the single field you need via `resp.Plan.SetAttribute(...)`. (#343)
- **Only use `UseStateForUnknown` for values stable across config changes.** It is useful for server-assigned IDs and stable server defaults, but wrong for computed values derived from mutable config. If an omitted computed field is derived from another attribute (e.g. Bedrock `region` from `base_url`), preserving prior state can produce "Provider produced inconsistent result after apply" when the source attribute changes. Derive the value in a plan modifier (`bedrockRegionPlanModifier`) or keep prior state only while the source is unchanged (`useStateForUnknownUnlessChanged`); a bare unknown shows `(known after apply)` on every update. Separately, an `Optional`+`Computed` attribute keeps its old value when it is removed from config, with or without this modifier: use `Optional` alone when removal should clear it. (#368, #408)
- **Never `defer` inside a `for`/retry loop.** Go runs `defer` at function return, not loop-iteration end, so closers accumulate. Extract the loop body into its own function (e.g. `waitForJobOnce`). (#308)
- **Don't default a server-computed field to `""` and send it.** Some Coder fields are server-computed (e.g. organization `display_name` defaults to `name`); sending an empty default causes drift/spurious updates. Mirror server behavior or leave it `Computed`. (#183, #190)
- **Update can be more permissive than create.** An API's update/PATCH path may not re-check the invariants its create path enforces, so a PATCH can clear a required field and leave a resource that create would have rejected. Validate the planned effective state before sending a PATCH; but the server preserves omitted write-only secrets, so don't re-require them on an unchanged `*_wo_version`. (#368)
- **Map the server's `""` back to null when building state.** When `codersdk` types an optional field as plain `string` (not `*string`), an absent JSON key decodes to `""` — absent and empty are indistinguishable — but a config that omits the attribute plans as null. Writing `types.StringValue("")` into state where the plan is null breaks Terraform's contract that final state equals every known planned value — surfacing as "Provider produced inconsistent result after apply", masked as "inconsistent values for sensitive attribute" when the value sits in a nested block with sensitive leaves. Use `stringValueOrNull` so absence has one representation. (#384)
- **Reject a configured `""` on `string,omitempty` attributes with `stringvalidator.LengthAtLeast(1)`.** The write direction of the same collapse: `omitempty` drops `""` from the request, nothing is stored, and the readback is null — so even with the state mapping above, apply fails with the mismatch inverted (plan `""` ≠ state null). The validator turns that into a clear validate-time error; omitting the attribute is the only way to say unset. It checks config only (never the computed plan), so it's safe on `Optional`+`Computed` — but skip it on `*string` fields where `""` is a real value distinct from unset. (#384)
- **Detect "is this a create?" with `req.State.Raw.IsNull()`.** Import populates state without ever running `Create()`, so this is true only for a genuine create and doesn't misfire on the first plan after `terraform import`. Pair it with `req.ConfigValue.IsNull()` — the attribute is *definitely* omitted, not merely unknown — to enforce "required on create" at plan time. (#383)
- **Check a collection's null/unknown-ness explicitly; never rely on `len()` alone.** `len(data.Xs) == 0` conflates null ("user omitted it"), unknown ("not decided yet"), and empty ("user wrote `[]`") — three cases that usually need different handling at plan time. Test `IsNull()`/`IsUnknown()` on the framework value first, and only reason about length once the value is known. (#383)
- **Many stock validators skip null/unknown values.** e.g. `listvalidator.SizeAtLeast(1)` early-returns on both — which is what makes it compatible with `Optional` — so it rejects an explicit `[]` but can't reject an *omitted* attribute. If null itself must be rejected, handle it explicitly in a plan modifier or custom validator. (#383)
- **State movers run before `Configure()` — they must be fully offline.** Terraform Core calls the `MoveResourceState` RPC before `ConfigureProvider` (hashicorp/terraform#35922), so inside a `StateMover` `r.data` is always nil — any dependence on the client or `DefaultOrganizationID` fails deterministically for every `moved`-block user. Carry over only what the source state contains, write null for values the mover can't know, and let the first apply adopt the configured value (`resolveOrganizationID`, adoption-friendly `RequiresReplaceIf`, warn-and-preserve `Read`). (coder/dogfood#453)
- **Two `ModifyPlan` traps.** It also runs on destroy, where the plan is null: return on `req.Plan.Raw.IsNull()` before `req.Plan.Get` (`GetAttribute` on a null plan is safe). And `resp.RequiresReplace` is always empty on entry, because the framework keeps the attribute-level replace paths apart, so a branch on it never fires and a unit test that fills the list by hand hides that; put `RequiresReplaceIf` on the attribute (`settings` in `coderd_ai_provider`). (#447, #451)
- **Never call `resp.State.RemoveResource` in a data source `Read`.** Terraform core then fails with "Provider produced null object". Return an error diagnostic, as `coderd_user` does; the other data sources predate this rule. (#403)
- **Don't write the planned value into state when the server returned one.** If Coder normalises it (trims `display_name`), the next refresh flips state back and the same update is planned again. Build state from the response, and either reject the un-normalised form in config or give the attribute a type with semantic equality (`agentsSystemPromptTextValue`). (#371, #399, #414)
- **`DeprecationMessage` deprecates a whole attribute, not one value.** It warns on any configured value and reads config only. To deprecate one value, or a value the server set on an `Optional`+`Computed` attribute, warn from `ModifyPlan` on the planned value (`use_classic_parameter_flow`). (#471)

## Testing patterns

- **What needs `TF_ACC=1` is decided by the test's name, not `IsUnitTest`.** Plain `Test*` funcs (e.g. `TestReconcileVersionIDs`, `TestUUID*`, `TestWaitForJob*`, `TestValidateListUnknownTFVars`) are pure Go unit tests that run with no flag and no server. Every `TestAcc*` func opens with `if os.Getenv("TF_ACC") == "" { t.Skip() }`, so it runs only under `TF_ACC=1` — `IsUnitTest: true` does **not** exempt it (a missing guard would let `resource.Test` run the body anyway, so keep the guard on every `TestAcc*` func).
- **Among `TF_ACC=1` tests, only some need a server.** Schema/`ValidateConfig` errors use `resource.Test` with `IsUnitTest: true` and `ExpectError: regexp.MustCompile(...)`; they fire before `Configure()`, so **no server is needed** (the `TF_ACC=1` flag still is).
- **Tests that reach plan/apply need a reachable server.** `Configure()` calls `client.User(ctx, Me)` (to resolve the default org) and `client.Entitlements(ctx)`, so a bogus URL fails with connection-refused even for `PlanOnly`. Use `newMockServer(nil)` (from `provider_headers_test.go`) for plan-only/deferral unit tests.
- **Deferral tests:** inject unknown values with a `terraform_data.x.output` reference, then assert the plan succeeds using `PlanOnly: true` + `ExpectNonEmptyPlan: true` (PlanOnly with a non-empty plan otherwise errors with "The non-refresh plan was not empty").
- **Reproduce the "unknown var" class of bug** with required (no-default) variables via `TestStep.ConfigVariables`: the validate walk evaluates required vars as unknown. Literal-interpolated configs and vars-with-defaults do *not* catch it. (#305)
- **Test `moved` blocks through the real lifecycle, not by invoking the mover directly.** A hand-built `StateMover` request with pre-populated `r.data` proves nothing about RPC ordering (coder/dogfood#453). Use a two-step `resource.Test`: step 1 persists old-schema state via the in-test `legacyCoderdProvider`, step 2 runs the real factories with the `moved` block and asserts plan actions and final state. If the mover checks the source provider address, set `t.Setenv(resource.EnvTfAccProviderNamespace, "coder")` (the harness defaults to `hashicorp/`; precludes `t.Parallel()`).
- **Test plan-time rules against the server, not against your reading of it.** The rules come from the SDK (`codersdk.ParseSkillContent` for `coderd_agents_skill`) or, when the SDK exports none, from a copy in the provider. In both cases send each sample to a real Coder first and expect the plan to fail exactly when the server refuses it (`TestAccAgentsSkillResourceContentRules`). A hard-coded `ExpectError` only restates the rules: a copy of the `SKILL.md` rules still missed three of them after two review rounds, and the first run of that test found all of them. The SDK holds the rules of one Coder version, so the same test shows when the server has moved ahead of it; when an older server still accepts a sample, skip it by the SDK error that names the rule (`codersdk.ErrSkillInvocationKeyInvalid`) and the version that began to enforce it. (#477)
- **Acceptance tests** (the server-backed `TestAcc*` ones) share one Coder instance and therefore **cannot run subtests in parallel** — hence golangci's `paralleltest.ignore-missing-subtests: true`. Use `statecheck`/`ConfigPlanChecks` to assert plan/state.
- **Add a test only when it can fail for a reason of its own.** Extend an existing test first (`allow_workspace_renames` is one more step in `TestAccTemplateResource`). Drop a test that passes with the change reverted, re-checks a stock validator or a server response that cannot happen, or passes whenever the provider starts. A field that only arrives with a `codersdk` bump through an existing attribute needs no new test, example, or docs. (#434, #444, #447, #474)
- **CI does not run `integration/`.** It runs `go test ./internal/provider/` with `TF_ACC=1`, and `TestIntegration` skips under `TF_ACC=1`, so `make testacc` skips it too (on purpose: it is slow). Run the case you add or change (see Essential commands; `CODER_VERSION` picks the image tag). The cases prove that several resources work together end-to-end against a real Dockerized Coder; add coverage there for cross-resource behavior the per-resource tests in `internal/provider` can't cover. A case is `integration/<name>-test/main.tf` plus a row in the `TestIntegration` table; extend the case of the resource's feature area before adding one, unless it needs a newer Coder than that case's `minVersion`. (#453, #454)

## Boundaries

- **Never hand-edit generated files.** `docs/` is produced by `make gen` — change the schema and `examples/` instead, then regenerate. CI fails if `docs/` drifts.
- **Don't add a dependency without approval.** Prefer the standard library and existing helpers — check `internal/provider/util.go` first.
- **Touch only what the task requires.** No unrelated refactors, renames, or formatting churn outside the files you're changing.
- **Git safety:** never push to or force-push `main`; ask before pushing anything. Don't add AI attribution or `Co-Authored-By` trailers to commits.

## Definition of Done

Run this gate top-to-bottom before declaring a change complete. The task is not done until it passes — or you report the exact blocker:

```bash
make build                            # compiles
make fmt && git diff --exit-code      # CI fails on unformatted code
make gen && git diff --exit-code      # CI fails if generated docs drift
make lint
TF_ACC= go test ./internal/provider -run '<focused>' -count=1
```

## Commit and Pull Request Guidelines

Before committing, run the Definition of Done gate above and ensure it's clean.

- **Commit messages:** Conventional Commits — `type(scope): summary` (`fix:`, `feat:`, `chore:`, `test:`; scope like `coderd_user` or `internal/provider`). Squash-merge appends the PR number, e.g. `fix: handle unknown tf_vars at plan time (#362)`.
- **PR descriptions:** explain the problem (with the failing error/repro) and the fix; reference issues (`Closes #208`, `Refs #305`). Do not hard-wrap body lines. Do **not** add a "Testing" section that just lists tests you ran — CI covers acceptance testing across the Terraform version matrix.
- **Release notes:** write them like the last few releases (`gh release view <tag>`), not like GitHub's generated list. One entry per user-visible change: `- **Title** (#N)`, then one or two short sentences on what the user can now do, with "Requires Coder vX.Y.Z or later." when that applies. Leave out dependency bumps and CI changes.
- **Terraform version note:** the CI acceptance matrix runs TF 1.5–1.14, but write-only (`*_wo`) arguments require TF >= 1.11 when configured; document that requirement on any resource that uses them.
