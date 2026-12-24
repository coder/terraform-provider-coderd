---
name: verify-coderd-provider
description: Drive the coderd Terraform provider built from this checkout with the real Terraform CLI against a throwaway Coder deployment in Docker, and save evidence. Use after changing a resource, data source or the provider configuration, to reproduce a user's Terraform error, or when asked to verify, prove or try provider behavior end to end.
---

# Verify the coderd provider

The surface is HCL plus `terraform plan`, `apply`, `import` and `destroy`. This skill builds the provider from the checkout, starts Coder and PostgreSQL in Docker, runs the real Terraform CLI, and reads the result back from the Coder API.

It does not replace the tests. `internal/provider` tests stay the regression suite; `integration/` runs a fixed config once and skips every `TestIntegration` case without a license. Use this skill to see what a user sees.

All commands go through one script. `verify.sh` below means `.agents/skills/verify-coderd-provider/scripts/verify.sh`; run it with no arguments for its usage.

**Never run plain `terraform` against these configs.** If the shell has `CODER_URL` and `CODER_SESSION_TOKEN` set, as every Coder workspace does, a plain `terraform apply` changes that real deployment. `verify.sh tf` starts Terraform with a clean environment that points only at the throwaway one.

## Launch

Needs `docker` (running), `terraform` 1.11 or later, `go`, `curl`, `jq` and `git`, plus network access to `ghcr.io` and `us-docker.pkg.dev` for the images.

```bash
verify.sh up
```

It is ready when it prints `run <id> is up` and doctor's checks all say `ok`. That means more than an open port: the admin user exists, its session works, and a provisioner daemon is online, so templates can import. A failed `up` removes what it started.

Options, as environment variables of `up`:

- `CODER_VERSION=v2.38.13` runs an older Coder, for a `<name>MinVersion` check. The default is `latest`; doctor prints the version you got.
- `CODER_ENTERPRISE_LICENSE` is installed if it is set. Without it, licensed features are off. An Enterprise license leaves organizations, custom roles and service accounts off.
- `CODER_EXPERIMENTS=oauth2` enables experiments.
- `CODER_OAUTH2_PROVIDER_ENABLE=true` turns on the OAuth2 provider, which the OAuth2 app routes need (Coder v2.38 or later).
- `CODERD_VERIFY_ROOT` moves the run directories out of `$TMPDIR/coderd-verify`. Set it for every command, not only for `up`.

Runs do not share ports, containers, networks, state or the provider binary, so several can be live at once. When this checkout has more than one live run, name the one you mean: `CODERD_VERIFY_RUN=<id> verify.sh ...`. Do not drive a run that another agent started.

## Doctor

```bash
verify.sh doctor
```

Read-only; exit code 1 if any check fails. Run it before the first drive and after anything surprising.

- `FAIL provider binary is newer than the source`: you edited code after the build. Run `verify.sh build`; the live run keeps its Coder state.
- Any other `FAIL`: run `verify.sh down`, then `verify.sh up`.

## Drive

Read [`features/README.md`](features/README.md), then follow the file of the feature you changed. Each mapped feature has a config of the same name in `fixtures/`, copied into the run the first time you use it. Later edits to `fixtures/` do not reach a live run; edit the copy, whose path `verify.sh dir <name>` prints.

```bash
verify.sh tf users apply -auto-approve
verify.sh tf users plan -detailed-exitcode     # 0 = no changes, 2 = changes, 1 = error
verify.sh api GET /api/v2/users/jenkins        # exit code 22 on HTTP >= 400
```

For a change no fixture covers, use a name of your own. `dir` creates a config that has only the `required_providers` block and prints its path; edit `main.tf` there:

```bash
verify.sh dir my-change
verify.sh tf my-change plan
```

A resource change is proven when these hold, in this order. Skip a step only if the resource does not support it, and say so:

1. `apply` succeeds, and an `api GET` shows the values you configured.
2. `plan -detailed-exitcode` exits 0. Exit 2 here is a perpetual diff, a common provider bug that `apply` alone hides.
3. `apply` with one changed value updates in place (or replaces, if that is the design), and `api GET` shows the new value.
4. `state rm`, then `import`, then `plan` shows no change except values the API cannot return.
5. Delete the object with `api DELETE`; the next `plan` offers to create it again.
6. `destroy` succeeds, and `api GET` no longer finds the object.
7. An invalid value fails at `plan`, not at `apply`.

Do not run `terraform init`. The provider comes from `dev_overrides`, and the fixtures use no other provider.

## Evidence

Every `tf` and `api` call writes `evidence/<NNN>-<command>.txt` in the run directory, with the command, stdout, stderr and exit code, and prints the path. `run.json` next to `evidence/` records the commit and the Coder and Terraform versions. `down` adds Coder's own log as `evidence/coder.log`.

- Prove a write with `api GET`, not only with Terraform's output: the provider prints what it believes it wrote.
- Drive the public path: HCL and the Terraform CLI. Use `api` with a write method only to play the person who changes Coder outside Terraform.
- Keep the plan before a change and the readback after it, not just the last screen.
- `plan` proves the plan only. License and server-side rules fail at `apply`.
- Terraform's banner `Provider development overrides are in effect` shows that the local build ran. The screen output leaves it out; the evidence file has it.
- The configs hold only made-up passwords and keys. Keep it that way: evidence is plain text.

## Cleanup

```bash
verify.sh down
```

It removes the containers and the network that carry this run's label, and the run's binary, configs, state and admin token. It keeps `evidence/` and `run.json` and prints where they are. `verify.sh ls` lists every run, live or down. Run `down` after a failed attempt too.

Copy the evidence elsewhere if it must outlive `$TMPDIR`.
