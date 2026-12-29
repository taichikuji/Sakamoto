# Contributing to Sakamoto

Be respectful and constructive. Report bugs and propose features through the provided GitHub templates; search existing issues first.

## Setup

```bash
uv sync --locked
export TOKEN='YOUR_DISCORD_BOT_TOKEN'
uv run --locked python main.py
```

Install [uv](https://docs.astral.sh/uv/getting-started/installation/); it provisions Python 3.14 and creates the project's `.venv`. Create the token in the [Discord Developer Portal](https://discord.com/developers/applications). Use `uv run --locked ...` for project commands.

If configuration is in `.env`, use `uv run --locked --env-file .env python main.py`; uv does not load that file automatically.

Declare runtime dependencies in `pyproject.toml` with `uv add <package>` and development dependencies with `uv add --dev <package>`. Use `uv lock --upgrade-package <package>` for a targeted update. Commit `pyproject.toml` and `uv.lock` together when both change. The `davey>=0.1.6,<0.2` bound is intentional for Discord voice compatibility.

## Changes and tests

- Put always-on administration in `extensions/core/`. Put user-facing cogs in the domain extension that owns them, such as `extensions/audio/` or `extensions/moderation/`; follow the existing cog and `setup` pattern.
- Follow existing style, use clear names and appropriate type hints, and document non-obvious logic.
- Update relevant documentation and tests. Before opening a PR, run the relevant tests and verify no new warnings or errors.

Run the code-quality checks with:

```bash
uv run --locked ruff check .
uv run --locked ruff format --check .
uv run --locked pytest -q
```

## Pull requests

1. Fork the repository and branch from `main`.
2. Make and test a focused change.
3. Open a PR using the supplied template and link related issues.

## Commits

Use [semantic commit messages](https://gist.github.com/joshbuchea/6f47e86d2510bce28f8e7f42ae84c716):

```text
<type>(<scope>): <subject>
```

`scope` is optional. Types: `feat`, `fix`, `docs`, `style`, `refactor`, `test`, and `chore`.
