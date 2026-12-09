package handlers_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/Napam/beaverdream/cmd/serve/handlers"
	"github.com/Napam/beaverdream/db/world/generated/sqlc"
	"github.com/Napam/beaverdream/lib/webmaster"
)

func TestCreatePostStoresPostAndVersion(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()

	before, err := queries.CurrentSite(ctx)
	if err != nil {
		t.Fatalf("current site: %v", err)
	}

	rec := postForm(t, h.CreatePost, "/posts", url.Values{
		"author": {"eve"},
		"body":   {"make it matrix"},
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303", rec.Code)
	}
	if got := rec.Header().Get("Location"); got != "/worlds/test/" {
		t.Errorf("Location = %q, want /worlds/test/ so the page stays at the top", got)
	}

	posts, err := queries.ListPosts(ctx)
	if err != nil {
		t.Fatalf("list posts: %v", err)
	}
	if len(posts) != 1 {
		t.Fatalf("posts = %d, want only the new one", len(posts))
	}
	latest := posts[len(posts)-1]
	if latest.Body != "make it matrix" {
		t.Fatalf("latest post = %+v", latest)
	}
	if latest.Author != "dave" {
		t.Errorf("author = %q, want the cookie identity", latest.Author)
	}

	waitFor(t, "a new version", func() bool {
		site, err := queries.CurrentSite(ctx)
		return err == nil && site.ID > before.ID
	})
	after, err := queries.CurrentSite(ctx)
	if err != nil {
		t.Fatalf("current site: %v", err)
	}
	if !strings.Contains(after.Css, "00ff6a") {
		t.Errorf("new version does not carry the theme: %q", after.Css)
	}
	if !strings.Contains(after.Html, webmaster.PostsPlaceholder) {
		t.Errorf("new html lost the placeholder: %q", after.Html)
	}

	runs, err := queries.ListChangesets(ctx, 10)
	if err != nil {
		t.Fatalf("list runs: %v", err)
	}
	if len(runs) != 1 {
		t.Fatalf("runs = %d, want 1", len(runs))
	}
	if runs[0].Status != "changed" {
		t.Errorf("status = %q, want changed", runs[0].Status)
	}
	if runs[0].ID <= latest.ID {
		t.Error("the changeset did not come after the post it answered")
	}
	if !runs[0].VersionID.Valid {
		t.Error("the turn is not linked to the version it produced")
	}
	if !strings.Contains(runs[0].Messages, "set_site") {
		t.Error("run does not keep the tool calls")
	}
}

func TestIndexServesTheModelPageInline(t *testing.T) {
	h, _ := setup(t)

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req = withIdentity(req, "dave")
	rec := httptest.NewRecorder()
	h.Index(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Errorf("content type = %q", ct)
	}
	body := rec.Body.String()
	for _, want := range []string{
		"<!doctype html>",
		"<h1>beaverdream</h1>",
		`class="postbox"`,
		`action="posts"`,
		`posting as dave`,
		`/account`,
		`account`,
		`data-version="1"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("page is missing %q", want)
		}
	}
	if !strings.Contains(body, "no posts yet") {
		t.Error("empty page does not say it has no posts")
	}
	if strings.Contains(body, "rewrite") {
		t.Error("seed page gives away the gimmick")
	}
	if strings.Contains(body, "<iframe") || strings.Contains(body, "srcdoc") {
		t.Error("page is still sandboxed in an iframe")
	}
}

func TestIndexServesModelScripts(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()

	if _, err := queries.CreateSiteVersion(ctx, sqlc.CreateSiteVersionParams{
		Html:   `<script>document.title='owned'</script><h1>owned</h1>` + webmaster.PostsPlaceholder,
		Reason: "test",
	}); err != nil {
		t.Fatalf("create version: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req = withIdentity(req, "dave")
	rec := httptest.NewRecorder()
	h.Index(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `<script>document.title='owned'</script>`) {
		t.Error("model script was stripped from the page")
	}
}

func TestCreatePostWithoutIdentitySendsVisitorToTheGate(t *testing.T) {
	h, queries := setup(t)

	rec := postFormAs(t, h.CreatePost, "/posts", url.Values{
		"body": {"hello"},
	}, "")
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303", rec.Code)
	}
	if got := rec.Header().Get("Location"); got != "/worlds/test/" {
		t.Errorf("Location = %q, want /worlds/test/", got)
	}

	posts, err := queries.ListPosts(context.Background())
	if err != nil {
		t.Fatalf("list posts: %v", err)
	}
	if len(posts) != 0 {
		t.Fatalf("post without identity was stored: %+v", posts)
	}
}

type versionResponse struct {
	Version int64 `json:"version"`
	Post    int64 `json:"post"`
}

func getVersion(t *testing.T, h *handlers.Handlers, target string) versionResponse {
	t.Helper()
	rec := httptest.NewRecorder()
	h.Version(rec, httptest.NewRequest(http.MethodGet, target, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("%s: status = %d", target, rec.Code)
	}
	var resp versionResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("%s: decode %q: %v", target, rec.Body.String(), err)
	}
	return resp
}

func TestVersionReportsTheNewestPost(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()

	before := getVersion(t, h, "/version")
	if before.Post != 0 {
		t.Errorf("post = %d on an empty page, want 0", before.Post)
	}

	first, err := queries.CreatePost(ctx, sqlc.CreatePostParams{Author: "dave", Body: "one"})
	if err != nil {
		t.Fatalf("create post: %v", err)
	}
	mid := getVersion(t, h, "/version")
	if mid.Post != first.ID {
		t.Errorf("post = %d, want %d", mid.Post, first.ID)
	}

	second, err := queries.CreatePost(ctx, sqlc.CreatePostParams{Author: "erin", Body: "two"})
	if err != nil {
		t.Fatalf("create post: %v", err)
	}
	after := getVersion(t, h, "/version")
	if after.Post != second.ID {
		t.Errorf("post = %d, want %d", after.Post, second.ID)
	}
	if after.Version != mid.Version {
		t.Errorf("version moved on a post: %d -> %d", mid.Version, after.Version)
	}
}

func TestIndexCarriesTheNewestPostID(t *testing.T) {
	h, queries := setup(t)
	ctx := context.Background()

	var newest int64
	for _, body := range []string{"one", "two"} {
		post, err := queries.CreatePost(ctx, sqlc.CreatePostParams{Author: "dave", Body: body})
		if err != nil {
			t.Fatalf("create post: %v", err)
		}
		newest = post.ID
	}

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req = withIdentity(req, "dave")
	rec := httptest.NewRecorder()
	h.Index(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	want := `data-post="` + strconv.FormatInt(newest, 10) + `"`
	if !strings.Contains(rec.Body.String(), want) {
		t.Errorf("page is missing %s", want)
	}
	if got := getVersion(t, h, "/version").Post; got != newest {
		t.Errorf("/version post = %d, page says %d", got, newest)
	}
}

func TestPagesRenderWithAMissingIdentity(t *testing.T) {
	h, queries := setup(t)
	if _, err := queries.CreatePost(context.Background(), sqlc.CreatePostParams{
		Author: "ghost-identity", Body: "still readable",
	}); err != nil {
		t.Fatalf("create post: %v", err)
	}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req = withIdentity(req, "dave")
	rec := httptest.NewRecorder()
	h.Index(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	page := rec.Body.String()
	if !strings.Contains(page, "ghost-identity") || !strings.Contains(page, "still readable") {
		t.Error("a post whose identity is missing did not render with its fallback id")
	}
}
