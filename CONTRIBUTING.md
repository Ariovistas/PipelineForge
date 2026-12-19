# Contributing

Thanks for taking a look. Small, focused pull requests are easiest to review.

## Setup

- Go 1.22 or newer, Git, a POSIX shell.
- Node.js 22 only if you change the UI.

```sh
make build && make demo
```

## Before you open a pull request

```sh
make lint      # gofmt, go vet, eslint, tsc
make race      # Go tests with the race detector
cd ui && npm test
```

If you changed anything under `ui/`, run `make ui` and commit the rebuilt
`internal/api/ui`. CI fails when the committed build is out of date.

## Guidelines

- No new Go module dependencies without a strong reason; the project is
  stdlib only on purpose.
- Every state change goes through one `Store.Update` transaction and emits
  an audit event.
- New API routes declare the action they need in `internal/api/server.go`
  and get a role test in `internal/api/v1_test.go`.
- Tests and fixtures use synthetic values only. Never commit anything that
  looks like a real token or key.
- Keep the demo passing; add a check when you add a user-visible rule.
