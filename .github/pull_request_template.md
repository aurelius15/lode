## What was built

<!-- Milestone (SPEC §10) and the main pieces. Link the brief: docs/tasks/M<n>.md -->

## Decisions and deviations

<!-- New entries in docs/decisions.md, and anything that differs from SPEC.md. -->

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
- [ ] Docs updated: README status, `docs/decisions.md`, `docs/tasks/M<n>.md`
- [ ] No real hosts or secrets in code, tests, fixtures or commits

## Screens

<!-- Golden render(s) of new or changed screens, in a code block. -->
