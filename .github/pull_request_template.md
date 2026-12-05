## What changed

<!-- What the change does for a user (or for CI / the docs), and the main pieces. -->

## Decisions and deviations

<!-- New sections in docs/decisions.md and the SPEC.md sections updated. "None" if behaviour did not change. -->

## How to try it

```sh
make build && make it-up
export LODE_TEST_PASSWORD=lode-test
./lode --config example.config.yaml
```

## Checks

- [ ] `make ci` passes locally (tidy, vet, lint, test, race, build, cross, vuln)
- [ ] `make it` passes (integration, needs Docker)
- [ ] Review pass on the full diff; findings fixed or listed below
- [ ] Docs updated: `SPEC.md` (behaviour), `docs/decisions.md` (choices), README / help (user-visible)
- [ ] No real hosts or secrets in code, tests, fixtures or commits

## Screens

<!-- Golden render(s) of new or changed screens, in a code block. "None" otherwise. -->
