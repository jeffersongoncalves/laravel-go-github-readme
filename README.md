![Laravel Go GitHub Readme](banners/laravel-go-github-readme.png)

# Laravel Go GitHub Readme

[![Release](https://img.shields.io/github/v/release/jeffersongoncalves/laravel-go-github-readme?style=flat-square)](https://github.com/jeffersongoncalves/laravel-go-github-readme/releases)
[![Tests](https://img.shields.io/github/actions/workflow/status/jeffersongoncalves/laravel-go-github-readme/tests.yml?branch=main&label=tests&style=flat-square)](https://github.com/jeffersongoncalves/laravel-go-github-readme/actions/workflows/tests.yml)
[![License](https://img.shields.io/github/license/jeffersongoncalves/laravel-go-github-readme?style=flat-square)](LICENSE.md)

Fetch a GitHub repository README and render it to HTML in [Laravel for Go](https://go.laravel.com):

- conditional requests (ETag) after a check window, and a negative cache for missing READMEs;
- relative images point at raw.githubusercontent.com, relative links at github.com blob URLs;
- HTML helpers: external links, lazy images, scrollable tables.

Go port of [jeffersongoncalves/laravel-github-readme](https://github.com/jeffersongoncalves/laravel-github-readme). Markdown renders with [goldmark](https://github.com/yuin/goldmark) (GFM + footnotes).

> The returned HTML is **untrusted** (a third-party README). Raw HTML is dropped and unsafe link schemes are blanked, but sanitize it before display anyway.

> Laravel for Go is in beta (0.x). This module follows it and may break with it until 1.0.

## How it differs from the PHP package

- The cache is per process, in memory (the PHP package keeps a table and files on a disk): a restart fetches again. No migration, no revalidation job.
- `FetchHTML` returns `(html, ok, err)`: `ok` is false for a non-repo URL or a missing README; `err` is set when GitHub fails and nothing is cached (PHP returns `null`). With cached HTML, a failure serves the stale copy.
- No heading permalinks and no custom renderer hook.

## Installation

```bash
go get github.com/jeffersongoncalves/laravel-go-github-readme
```

```go
import githubreadme "github.com/jeffersongoncalves/laravel-go-github-readme"

laravel.Options{
	Packages: []laravel.Package{githubreadme.New()},
}
```

## Configuration

| Env | Default | Meaning |
|---|---|---|
| `GITHUB_TOKEN` / `GITHUB_README_TOKEN` | — | Raises the 60/h anonymous rate limit |
| `GITHUB_README_USER_AGENT` | `laravel-github-readme` | User-Agent sent to GitHub |
| `GITHUB_README_CHECK_INTERVAL` | `10` | Minutes the cached HTML is served without asking GitHub |
| `GITHUB_README_MISSING_TTL` | `1440` | Minutes a missing README is remembered |
| `GITHUB_README_TIMEOUT` | `8` | Request timeout, seconds |
| `GITHUB_README_API_URL` | `https://api.github.com` | API base URL (GitHub Enterprise) |

## Usage

```go
func show(r *web.Request) *web.Response {
	html, ok, err := githubreadme.From(r).FetchHTML(r, "https://github.com/acme/widget", "") // "" = default branch
	if err != nil {
		return web.Fail(err)
	}
	if !ok {
		return web.Abort(http.StatusNotFound)
	}
	html = githubreadme.MarkExternalLinks(html, "example.com")
	html = githubreadme.LazyloadImages(html)
	html = githubreadme.WrapTables(html)
	// sanitize, then render
}
```

`Revalidate(ctx, "acme/widget", ref)` asks GitHub now, ignoring the check window. The helpers `RepoFromURL`, `RenderMarkdown`, `RewriteRelativeAssets` and `RewriteRelativeLinks` are exported too.

## Testing

```bash
go test ./...
```

## License

The MIT License (MIT). See [LICENSE](LICENSE.md).
