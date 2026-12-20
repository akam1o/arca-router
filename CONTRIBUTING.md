# Contributing

Thanks for your interest in contributing to arca-router!

## Getting Started

- Search existing issues before opening a new one
- For non-trivial changes, please open an issue or discussion first to align on approach

## Go test coverage

Run `make coverage` from the repository root. CI keeps the full `coverage.out`
artifact and checks two statement-weighted minimums: 40% overall and 69%
for hand-written Go. The second figure excludes only files with the standard
Go `// Code generated … DO NOT EDIT.` header before the package declaration.
Both use the same `go test -coverprofile=coverage.out ./...` run. The floors
allow some platform variation. To check the v1.6.1 target of 80% for
hand-written Go against the same profile, run
`python3 scripts/check-coverage.py coverage.out --manual-minimum 80`.
The release checklist's overall coverage goal is tracked separately.
To inspect individual functions, run `go tool cover -func=coverage.out`.

## Documentation

Keep the English (`page.md`) and Japanese (`page.ja.md`) manuals together.
Use relative links so contributors can also read the Markdown on GitHub.
For a new page, update both `docs/README` indexes and `mkdocs.yml`.
Keep lab results tied to the versions actually tested.

From the repository root with Python 3.12:

```bash
python3 -m venv .venv-docs
. .venv-docs/bin/activate
python -m pip install -r requirements-docs.txt
mkdocs build --strict
mkdocs serve
```

Check both languages in the preview. Pages without translations fall back
to the original document. For publication, select **GitHub Actions** as the
Pages source and set the repository variable `PUBLISH_DOCS` to `true`.
The Documentation workflow publishes successful builds from `main` only.

## Developer Certificate of Origin (DCO)

To keep contributions easy for individuals and companies, we use a lightweight sign-off process.

By contributing, you agree that your work is submitted under the project license and that you have the right to submit it.

Please sign off your commits:

```bash
git commit -s
```

## Pull Requests

- Keep PRs focused and small when possible
- Include tests or reproduction steps where relevant
- Avoid including secrets or private keys in configs/logs

