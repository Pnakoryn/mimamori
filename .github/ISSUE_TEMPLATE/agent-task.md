---
name: "Task"
about: "A self-contained issue an agent can implement (agent-issue check <n> must pass)"
title: ""
labels:
  - model/local
---
<!-- Context: why this change and what exists today. An agent reads only this issue, its
     comments and the repo, so name the files, functions, ADRs and decisions it needs. -->

### Do
- <concrete change, naming files and functions>
- <edge cases, constraints, and what must not change>

### Done when
<observable acceptance criteria: the tests that must exist and pass, the behaviour that holds.
Every decision that matters belongs here or in a test; the loop only enforces what is checked.
Before filing: every file, function, field, route and test named above was grepped and exists (or
says "new:"); every existing test that pins the old behaviour is named in Do as a test to update;
every check is a command a loop session runs (`make ui-check` for the browser), and a check only a
person can make is a "Host step:" line.>

<!-- Optional: checks beyond `make build && make test && make lint && make lint-ci && make shellcheck` (.loop/config.json).
### Verify
```sh
go test ./internal/... -run TestSomething
```
-->

### Depends on
- #<issue> (remove the section if there is none)

---
Part of milestone "<milestone>". **Model: <local|sonnet|opus>** (the `model/*` label). <why this tier>
