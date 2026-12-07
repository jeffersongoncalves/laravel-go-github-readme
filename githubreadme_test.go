package githubreadme_test

import (
	"strings"
	"testing"

	laravel "go.laravel.com"
	"go.laravel.com/httpclienttest"
	"go.laravel.com/laraveltest"

	gr "github.com/jeffersongoncalves/laravel-go-github-readme"
)

func TestRepoAndRewrites(t *testing.T) {
	if repo, ok := gr.RepoFromURL("https://github.com/acme/widget/tree/main?x=1"); !ok || repo != "acme/widget" {
		t.Errorf("RepoFromURL = %q, %v", repo, ok)
	}
	if _, ok := gr.RepoFromURL("https://example.com/acme"); ok {
		t.Error("example.com is not a repo")
	}

	md := gr.RewriteRelativeAssets("![logo](./art/logo.png?raw=true) ![x](https://cdn/x.png) <img src='../.github/b.png'>", "acme/widget", "main")
	for _, want := range []string{
		"(https://raw.githubusercontent.com/acme/widget/main/art/logo.png)",
		"(https://cdn/x.png)",
		`<img src="https://raw.githubusercontent.com/acme/widget/main/.github/b.png"`,
	} {
		if !strings.Contains(md, want) {
			t.Errorf("assets: %q missing from %q", want, md)
		}
	}

	html := gr.RewriteRelativeLinks(`<a href="LICENSE.md">L</a> <a href="#usage">U</a> <a href="https://x.y">X</a>`, "acme/widget", "")
	for _, want := range []string{`<a href="https://github.com/acme/widget/blob/HEAD/LICENSE.md">`, `<a href="#usage">`, `<a href="https://x.y">`} {
		if !strings.Contains(html, want) {
			t.Errorf("links: %q missing from %q", want, html)
		}
	}
}

func TestMarkdownAndHTMLHelpers(t *testing.T) {
	html := gr.RenderMarkdown("# Hi\n\n<script>x</script>\n\n| a |\n|---|\n| 1 |\n\n[bad](javascript:alert(1))")
	if !strings.Contains(html, "<h1>Hi</h1>") || strings.Contains(html, "<script>") ||
		!strings.Contains(html, "<table>") || strings.Contains(html, "javascript:") {
		t.Errorf("RenderMarkdown = %q", html)
	}
	if !strings.Contains(gr.WrapTables(html), `<div class="md-table-scroll"><table>`) {
		t.Error("WrapTables")
	}

	links := gr.MarkExternalLinks(`<a href="https://other.com/x">o</a><a href="https://me.dev/y">m</a><a href="https://z.io" rel="me">z</a>`, "me.dev")
	for _, want := range []string{
		`<a href="https://other.com/x" target="_blank" rel="nofollow noopener">`,
		`<a href="https://me.dev/y">`,
		`<a href="https://z.io" rel="me" target="_blank">`,
	} {
		if !strings.Contains(links, want) {
			t.Errorf("external: %q missing from %q", want, links)
		}
	}

	want := `<img src="a.png" decoding="async"><img src="b.png" decoding="async" loading="lazy">`
	if got := gr.LazyloadImages(`<img src="a.png" /><img src="b.png">`); got != want {
		t.Errorf("LazyloadImages = %q", got)
	}
}

func TestFetchesRendersAndCaches(t *testing.T) {
	client := laraveltest.New(t, laravel.Options{Packages: []laravel.Package{gr.New()}})
	fake := httpclienttest.New(client).
		Respond("https://api.github.com/repos/acme/widget/readme*", httpclienttest.Text("# Widget\n\n![l](art/l.png)").WithHeader("ETag", `"abc"`)).
		Respond("https://api.github.com/repos/acme/widget", httpclienttest.JSON(map[string]string{"default_branch": "main"})).
		Respond("https://api.github.com/repos/acme/gone/readme*", httpclienttest.Status(404))
	ctx := client.Context()
	readme := gr.From(ctx)

	html, ok, err := readme.FetchHTML(ctx, "https://github.com/acme/widget", "")
	if err != nil || !ok || !strings.Contains(html, "<h1>Widget</h1>") ||
		!strings.Contains(html, "https://raw.githubusercontent.com/acme/widget/main/art/l.png") {
		t.Fatalf("FetchHTML = %q, %v, %v", html, ok, err)
	}
	// Second call is served from the cache within the check window.
	if _, ok, err := readme.FetchHTML(ctx, "https://github.com/acme/widget", ""); !ok || err != nil {
		t.Fatalf("cached = %v, %v", ok, err)
	}
	for range 2 {
		if _, ok, err := readme.FetchHTML(ctx, "https://github.com/acme/gone", ""); ok || err != nil {
			t.Fatalf("gone = %v, %v", ok, err)
		}
	}

	fake.AssertSentCount(3) // readme + default branch + one 404
	sent := fake.Sent()[0]
	if !sent.HasHeader("Accept", "application/vnd.github.raw") || !sent.HasHeader("User-Agent", "laravel-github-readme") {
		t.Errorf("headers = %+v", sent)
	}

	// Revalidate sends the ETag; a 304 keeps the cached HTML.
	fake.Respond("https://api.github.com/repos/acme/widget/readme*", httpclienttest.Status(304))
	if again, ok, err := readme.Revalidate(ctx, "acme/widget", ""); err != nil || !ok || again != html {
		t.Fatalf("Revalidate = %v, %v", ok, err)
	}
	if last := fake.Sent()[3]; !last.HasHeader("If-None-Match", `"abc"`) {
		t.Errorf("no If-None-Match: %+v", last)
	}
}
