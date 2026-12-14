# Contributing to MOS NodeControl

Read AGENTS.md, docs/mos-platform-notes.md and docs/DEVELOPMENT.md before changing MOS integration. Keep public fixtures synthetic and describe verified upstream interfaces in your own words. An identifier in a test or document is a made-up value: `make hygiene` accepts a UUID only when it starts with `00000000-0000-` or is listed in `tests/sample-ids.txt`. A new dependency that ends up in the package needs its licence read and a line in `packaging/dependencies.txt`, or `make test-package` fails. A request that one server sends to another keeps its fields: an older server refuses a request with a field it does not know (see `agent/internal/control/wire_test.go`). Document changes to a durable format or authority transition in DECISIONS.md.

Use a short checkout path. Install the Go version in agent/go.mod, Node 20.19 or a compatible toolchain, npm, make, shellcheck, dpkg-deb and start-stop-daemon. Run make test, make test-race, make package and make test-package. The harness starts temporary processes with Unix sockets in the checkout. Add crash and retry coverage whenever behavior depends on journal state.

Report the exact checks you ran, their environment, and the remaining MOS acceptance steps. Private lab output stays outside this repository. Release candidates require the acceptance evidence listed in docs/ROADMAP.md.
