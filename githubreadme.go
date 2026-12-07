// Package githubreadme fetches a GitHub repository README and renders it to HTML for Laravel
// for Go: conditional (ETag) requests, a check window and a negative cache, relative
// asset/link rewriting, and HTML helpers (external links, lazy images, scrollable tables).
//
// The returned HTML is UNTRUSTED (a third-party README). Sanitize it before display.
package githubreadme

import (
	"bytes"
	"context"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/extension"
	laravel "go.laravel.com"
	"go.laravel.com/httpclient"
)

// Config holds the package settings.
type Config struct {
	Token     string // GITHUB_TOKEN or GITHUB_README_TOKEN (raises the 60/h anonymous limit)
	UserAgent string // GITHUB_README_USER_AGENT, default "laravel-github-readme"
	// Serve the cached HTML without asking GitHub for this long.
	// GITHUB_README_CHECK_INTERVAL (minutes), default 10.
	CheckInterval time.Duration
	// Remember a missing README for this long. GITHUB_README_MISSING_TTL (minutes), default 1440.
	MissingTTL time.Duration
	APIURL     string        // GITHUB_README_API_URL, default "https://api.github.com"
	Timeout    time.Duration // GITHUB_README_TIMEOUT (seconds), default 8
}

// DefaultConfig is the config without env vars.
func DefaultConfig() Config {
	return Config{
		UserAgent:     "laravel-github-readme",
		CheckInterval: 10 * time.Minute,
		MissingTTL:    24 * time.Hour,
		APIURL:        "https://api.github.com",
		Timeout:       8 * time.Second,
	}
}

type entry struct {
	html          string
	found         bool
	etag          string
	defaultBranch string
	checked       time.Time
}

type key struct{ repo, ref string }

// Readme is the README fetcher, with a per-process cache keyed by repo + ref.
type Readme struct {
	configure []func(cfg *Config)
	config    Config

	mu    sync.Mutex
	cache map[key]entry // ponytail: per-process memory cache, lost on restart; move to the cache store if that matters
}

// New returns the package. configure runs after the env vars.
func New(configure ...func(cfg *Config)) *Readme {
	cfg := DefaultConfig()
	for _, c := range configure {
		c(&cfg)
	}
	return &Readme{configure: configure, config: cfg, cache: map[key]entry{}}
}

// WithConfig returns a fetcher with cfg as is, for use outside the framework's Register.
func WithConfig(cfg Config) *Readme { return &Readme{config: cfg, cache: map[key]entry{}} }

// Register reads GITHUB_README_* and binds the fetcher.
func (g *Readme) Register(app *laravel.Registrar) error {
	env := app.Env()
	cfg := DefaultConfig()
	cfg.Token = env.String("GITHUB_TOKEN", env.String("GITHUB_README_TOKEN", ""))
	cfg.UserAgent = env.String("GITHUB_README_USER_AGENT", cfg.UserAgent)
	cfg.CheckInterval = time.Duration(env.Int("GITHUB_README_CHECK_INTERVAL", 10)) * time.Minute
	cfg.MissingTTL = time.Duration(env.Int("GITHUB_README_MISSING_TTL", 1440)) * time.Minute
	cfg.APIURL = env.String("GITHUB_README_API_URL", cfg.APIURL)
	cfg.Timeout = time.Duration(env.Int("GITHUB_README_TIMEOUT", 8)) * time.Second
	for _, c := range g.configure {
		c(&cfg)
	}
	g.mu.Lock()
	g.config, g.cache = cfg, map[key]entry{}
	g.mu.Unlock()
	app.Services(g)
	return nil
}

// From resolves the registered fetcher.
func From(ctx context.Context) *Readme { return laravel.ServicesOf[*Readme](ctx) }

func (g *Readme) http(accept string) *httpclient.Client {
	c := httpclient.BaseURL(strings.TrimRight(g.config.APIURL, "/")).
		Header("User-Agent", g.config.UserAgent).Accept(accept).Timeout(g.config.Timeout)
	if g.config.Token != "" {
		c = c.Token(g.config.Token)
	}
	return c
}

func (g *Readme) entry(k key) (entry, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	e, ok := g.cache[k]
	return e, ok
}

func (g *Readme) store(k key, e entry) {
	g.mu.Lock()
	g.cache[k] = e
	g.mu.Unlock()
}

func refKey(ref string) string {
	if ref == "" {
		return "default"
	}
	return ref
}

// FetchHTML returns the README HTML for a GitHub URL (any github.com/owner/repo... link).
// ref "" = the default branch. ok is false when the URL isn't a repo or the README is
// missing. err is set when GitHub fails and nothing is cached; with cached HTML, a failure
// serves the stale copy.
func (g *Readme) FetchHTML(ctx context.Context, githubURL, ref string) (html string, ok bool, err error) {
	repo, found := RepoFromURL(githubURL)
	if !found {
		return "", false, nil
	}
	k := key{repo, refKey(ref)}
	cached, hasCache := g.entry(k)
	if hasCache {
		age := time.Since(cached.checked)
		switch {
		case cached.found && age < g.config.CheckInterval:
			return cached.html, true, nil
		case !cached.found && age < g.config.MissingTTL:
			return "", false, nil
		}
	}
	return g.refresh(ctx, repo, ref, k, cached)
}

// Revalidate asks GitHub now, ignoring the check window. repo is owner/repo.
func (g *Readme) Revalidate(ctx context.Context, repo, ref string) (string, bool, error) {
	k := key{repo, refKey(ref)}
	cached, _ := g.entry(k)
	return g.refresh(ctx, repo, ref, k, cached)
}

func (g *Readme) refresh(ctx context.Context, repo, ref string, k key, cached entry) (string, bool, error) {
	c := g.http("application/vnd.github.raw")
	// Only send If-None-Match with HTML in hand, or a 304 would leave nothing to serve.
	if cached.found && cached.etag != "" {
		c = c.Header("If-None-Match", cached.etag)
	}
	if ref != "" {
		c = c.Query(url.Values{"ref": {ref}})
	}
	res, err := c.Get(ctx, "/repos/"+repo+"/readme")
	now := time.Now()

	switch {
	case err == nil && res.Status == 304 && cached.found:
		cached.checked = now
		g.store(k, cached)
		return cached.html, true, nil
	case err == nil && res.Status == 200:
		branch := ref
		if branch == "" {
			branch = cached.defaultBranch
		}
		if branch == "" {
			branch = g.defaultBranch(ctx, repo)
		}
		markdown := RewriteRelativeAssets(res.Text(), repo, branch)
		html := RewriteRelativeLinks(RenderMarkdown(markdown), repo, branch)
		g.store(k, entry{html: html, found: true, etag: res.Header.Get("ETag"), defaultBranch: branch, checked: now})
		return html, true, nil
	case err == nil && res.Status == 404:
		g.store(k, entry{checked: now})
		return "", false, nil
	case cached.found: // network/API error: serve the stale HTML
		cached.checked = now
		g.store(k, cached)
		return cached.html, true, nil
	case err != nil:
		return "", false, err
	default:
		return "", false, res.EnsureSuccessful()
	}
}

func (g *Readme) defaultBranch(ctx context.Context, repo string) string {
	res, err := g.http("application/vnd.github+json").Get(ctx, "/repos/"+repo)
	if err != nil || res.Failed() {
		return ""
	}
	body, err := res.JSON[struct {
		DefaultBranch string `json:"default_branch"`
	}]()
	if err != nil {
		return ""
	}
	return body.DefaultBranch
}

var (
	repoRE      = regexp.MustCompile(`(?i)github\.com/([^/]+/[^/?#]+)`)
	relPrefixRE = regexp.MustCompile(`^(?:\.{1,2}(?:/|$)|/)+`)
)

// attrValue matches a double-quoted, single-quoted or bare attribute value (3 groups).
const attrValue = `(?:"([^"]*)"|'([^']*)'|([^\s"'>]+))`

// RepoFromURL returns owner/repo from any github.com URL.
func RepoFromURL(u string) (string, bool) {
	m := repoRE.FindStringSubmatch(u)
	if m == nil {
		return "", false
	}
	return strings.TrimRight(m[1], "/"), true
}

// stripRelativePrefix strips leading ./, ../ and / so the path joins the repo-root base URL.
func stripRelativePrefix(path string) string {
	return path[len(relPrefixRE.FindString(path)):]
}

// replaceSubmatch is regexp.ReplaceAllStringFunc with the submatches.
func replaceSubmatch(re *regexp.Regexp, s string, fn func(m []string) string) string {
	return re.ReplaceAllStringFunc(s, func(match string) string { return fn(re.FindStringSubmatch(match)) })
}

var (
	mdImageRE  = regexp.MustCompile(`(!\[[^\]]*\]\()([^)]+)(\))`)
	imgSrcRE   = regexp.MustCompile(`(?i)<img\b([^>]*?)\ssrc=` + attrValue)
	absoluteRE = regexp.MustCompile(`(?i)^(https?://|//|data:)`)
	rawRE      = regexp.MustCompile(`(?i)[?&]raw=true\b`)
	anchorRE   = regexp.MustCompile(`(?i)<a([^>]*?)\shref=` + attrValue + `([^>]*)>`)
	skipLinkRE = regexp.MustCompile(`(?i)^(https?:|//|mailto:|tel:|javascript:|data:|#)`)
)

func orHEAD(ref string) string {
	if ref == "" {
		return "HEAD"
	}
	return ref
}

// RewriteRelativeAssets points relative image sources (markdown and <img>) at
// raw.githubusercontent.com. ref "" = HEAD.
func RewriteRelativeAssets(markdown, repo, ref string) string {
	base := "https://raw.githubusercontent.com/" + repo + "/" + orHEAD(ref) + "/"
	rewrite := func(src string) string {
		src = strings.TrimSpace(src)
		if absoluteRE.MatchString(src) {
			return src
		}
		return base + stripRelativePrefix(rawRE.ReplaceAllString(src, ""))
	}
	markdown = replaceSubmatch(mdImageRE, markdown, func(m []string) string { return m[1] + rewrite(m[2]) + m[3] })
	return replaceSubmatch(imgSrcRE, markdown, func(m []string) string {
		src := strings.TrimSpace(m[2] + m[3] + m[4])
		u := rewrite(src)
		if src == "" || u == src {
			return m[0]
		}
		return "<img" + m[1] + ` src="` + strings.ReplaceAll(u, `"`, "&quot;") + `"`
	})
}

// RewriteRelativeLinks points relative <a href> URLs at github.com blob URLs. ref "" = HEAD.
func RewriteRelativeLinks(html, repo, ref string) string {
	base := "https://github.com/" + repo + "/blob/" + orHEAD(ref) + "/"
	return replaceSubmatch(anchorRE, html, func(m []string) string {
		href := strings.TrimSpace(m[2] + m[3] + m[4])
		if href == "" || skipLinkRE.MatchString(href) {
			return m[0]
		}
		u := strings.ReplaceAll(base+stripRelativePrefix(href), `"`, "&quot;")
		return "<a" + m[1] + ` href="` + u + `"` + m[5] + ">"
	})
}

var markdown = goldmark.New(goldmark.WithExtensions(extension.GFM, extension.Footnote))

// RenderMarkdown renders GitHub-flavoured markdown to HTML. Raw HTML is dropped and unsafe
// link schemes (javascript:, vbscript:, file:, data: outside images) are blanked.
func RenderMarkdown(md string) string {
	var buf bytes.Buffer
	if err := markdown.Convert([]byte(md), &buf); err != nil {
		return ""
	}
	return buf.String()
}

var (
	externalRE = regexp.MustCompile(`(?i)<a([^>]*?)\shref="(https?://[^"]+)"([^>]*)>`)
	hostRE     = regexp.MustCompile(`(?i)^https?://([^/:?#]+)`)
	targetRE   = regexp.MustCompile(`(?i)\btarget\s*=`)
	relRE      = regexp.MustCompile(`(?i)\brel\s*=`)
)

// MarkExternalLinks adds target="_blank" rel="nofollow noopener" to off-site absolute links
// (existing target/rel kept).
func MarkExternalLinks(html, selfHost string) string {
	selfHost = strings.ToLower(strings.TrimSpace(selfHost))
	return replaceSubmatch(externalRE, html, func(m []string) string {
		var host string
		if h := hostRE.FindStringSubmatch(m[2]); h != nil {
			host = strings.ToLower(h[1])
		}
		if host == "" || host == selfHost {
			return m[0]
		}
		attrs := m[1] + m[3]
		extras := ""
		if !targetRE.MatchString(attrs) {
			extras += ` target="_blank"`
		}
		if !relRE.MatchString(attrs) {
			extras += ` rel="nofollow noopener"`
		}
		if extras == "" {
			return m[0]
		}
		return "<a" + m[1] + ` href="` + m[2] + `"` + m[3] + extras + ">"
	})
}

var (
	imgRE      = regexp.MustCompile(`(?i)<img\b([^>]*?)>`)
	decodingRE = regexp.MustCompile(`(?i)\bdecoding\s*=`)
	loadingRE  = regexp.MustCompile(`(?i)\bloading\s*=`)
)

// LazyloadImages sets decoding="async" on every image and loading="lazy" on all but the first
// (the LCP banner).
func LazyloadImages(html string) string {
	index := 0
	return replaceSubmatch(imgRE, html, func(m []string) string {
		attrs := dropSelfClosing(m[1])
		first := index == 0
		index++
		extras := ""
		if !decodingRE.MatchString(attrs) {
			extras += ` decoding="async"`
		}
		if !first && !loadingRE.MatchString(attrs) {
			extras += ` loading="lazy"`
		}
		if extras == "" {
			return m[0]
		}
		return "<img" + attrs + extras + ">"
	})
}

// dropSelfClosing drops a self-closing slash after whitespace or a quote; an unquoted
// src=x/ keeps its own.
func dropSelfClosing(attrs string) string {
	trimmed := strings.TrimRight(attrs, " \t\r\n")
	rest, ok := strings.CutSuffix(trimmed, "/")
	switch {
	case !ok:
		return trimmed
	case rest == "" || strings.TrimRight(rest, " \t\r\n") != rest:
		return strings.TrimRight(rest, " \t\r\n")
	case strings.HasSuffix(rest, `"`) || strings.HasSuffix(rest, "'"):
		return rest
	default:
		return trimmed
	}
}

var tableRE = regexp.MustCompile(`(?is)<table\b[^>]*>.*?</table>`)

// WrapTables wraps each <table> in <div class="md-table-scroll">.
func WrapTables(html string) string {
	return tableRE.ReplaceAllString(html, `<div class="md-table-scroll">$0</div>`)
}
