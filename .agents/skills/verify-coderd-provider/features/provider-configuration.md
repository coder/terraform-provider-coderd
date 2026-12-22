# Provider configuration

The `provider "coderd"` block, or environment variables, tell the provider which deployment to manage and as whom. A wrong or missing value must fail before anything is changed, with an error that names the problem.

## Sub-features

- `config-env` uses `CODER_URL` and `CODER_SESSION_TOKEN`.
- `config-block` uses `url` and `token` from the provider block, over the environment.
- `config-missing` reports a missing URL.
- `config-bad-token` reports a rejected token.
- `config-unreachable` reports a deployment that does not answer.
- `config-headers` sends extra headers with every request.

## How to get to it (user POV)

- Set `CODER_URL` and `CODER_SESSION_TOKEN`, with an empty provider block or none.
- Set `url`, `token`, `headers` or `default_organization_id` in the provider block.
- Set `CODER_HEADER` to comma-separated `key=value` pairs.

## Driving it with verify.sh

Preconditions:

- The baseline holds. The fixture changes nothing; it only reads the default organization.

- **Environment.** Run `verify.sh tf provider-configuration plan`. Exit code 0 and `organization = "coder"`.
- **Bad token in the block.** Run `verify.sh tf provider-configuration plan -var token=not-a-token`. Exit code 1 and `401`. The environment still has a valid token, so this also proves that the block wins.
- **Unreachable URL in the block.** Run `verify.sh tf provider-configuration plan -var url=http://127.0.0.1:1`. Exit code 1 and `connection refused`.
- **Headers.** Run `verify.sh tf provider-configuration plan -var 'headers={"Cookie":"coder_session_token=not-a-token"}'`. Exit code 1 and `401`: Coder reads the session cookie before the token header, so the header reached it. With `-var 'headers={"X-Verify":"1"}'` the plan exits 0.
- **Missing URL.** `verify.sh tf` always sets the environment, so run Terraform directly with an empty one, exactly like this:

  ```bash
  D=$(verify.sh dir provider-configuration)
  env -i PATH="$PATH" HOME="$HOME" TF_CLI_CONFIG_FILE="$D/../../terraform.tfrc" terraform -chdir="$D" plan -no-color
  ```

  Exit code 1 and `url or $CODER_URL is required`. This call writes no evidence file; save its output yourself.

## Gotchas

- An invalid or unreachable deployment fails under the title `default_organization_id`, because looking that up is the first request. Read the text below the title.
- `-var url=` does not test a missing URL: an empty string falls back to the environment.
- A header cannot replace the session token: the provider's own `Coder-Session-Token` comes first. Use `Cookie` as above.
- `CODER_HEADER` and `default_organization_id` have no step here. `verify.sh tf` drops `CODER_HEADER`, and a second organization needs a Premium license.
