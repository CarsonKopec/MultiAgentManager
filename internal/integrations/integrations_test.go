package integrations

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"crew/internal/config"
	"crew/internal/integrations/mcptest"
	"crew/internal/redact"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestMain(m *testing.M) {
	mcptest.MaybeServeStdio()
	os.Exit(m.Run())
}

func names(ts []Tool) string {
	var out []string
	for _, t := range ts {
		out = append(out, t.Exposed+":"+t.Mode.String())
	}
	return strings.Join(out, " ")
}

func TestPolicy(t *testing.T) {
	cfg := &config.MCPServer{Allow: []string{"get*"}, Approve: []string{"merge_*"}, Deny: []string{"delete_*"}}
	cases := []struct {
		name     string
		readOnly bool
		mode     Mode
		visible  bool
	}{
		{"get_issue", false, Run, true},    // allow glob
		{"list_issues", true, Run, true},   // annotated read-only
		{"create_issue", false, Ask, true}, // default for unannotated tools
		{"merge_pr", true, Ask, true},      // approve beats read-only
		{"delete_repo", true, Run, false},  // denied
		{"merge_get", false, Ask, true},    // approve beats allow
	}
	for _, c := range cases {
		mode, vis := Policy(cfg, c.name, c.readOnly)
		if vis != c.visible || (vis && mode != c.mode) {
			t.Errorf("%s: got %v %v, want %v %v", c.name, mode, vis, c.mode, c.visible)
		}
	}
	cfg.ReadOnly = true
	if _, vis := Policy(cfg, "create_issue", false); vis {
		t.Error("read_only hides tools that would ask")
	}
	if mode, vis := Policy(cfg, "get_issue", false); !vis || mode != Run {
		t.Error("read_only keeps allowed tools")
	}
}

func TestHTTPServer(t *testing.T) {
	t.Setenv("CREW_TEST_CI_USER", "ci-bot")
	t.Setenv("CREW_TEST_CI_PASS", "s3cret-pass-123")
	want := "Basic " + base64.StdEncoding.EncodeToString([]byte("ci-bot:s3cret-pass-123"))
	calls := &mcptest.Calls{}
	srv := mcptest.ServeHTTP(calls, func(r *http.Request) error {
		if r.Header.Get("Authorization") != want {
			return errors.New("bad credentials")
		}
		return nil
	})
	defer srv.Close()

	red := redact.New()
	cfg := map[string]*config.MCPServer{
		"ci": {URL: srv.URL, BasicAuth: &config.BasicAuth{User: "${CREW_TEST_CI_USER}", Password: "${CREW_TEST_CI_PASS}"},
			Agents: []string{"developer"}, Deny: []string{"slow"}, TimeoutSeconds: 10},
	}
	m := New(cfg, t.TempDir(), red, t.Logf)
	defer m.Close()
	ctx := context.Background()

	if got := m.ToolsFor(ctx, "planner", "planner"); len(got) != 0 {
		t.Fatalf("planner should see nothing: %s", names(got))
	}
	got := names(m.ToolsFor(ctx, "dev", "developer"))
	for _, w := range []string{"ci__get_thing:run", "ci__create_thing:ask", "ci__env:run"} {
		if !strings.Contains(got, w) {
			t.Errorf("missing %s in %s", w, got)
		}
	}
	if strings.Contains(got, "ci__slow") {
		t.Errorf("denied tool listed: %s", got)
	}
	if !m.Owns("ci__get_thing") || m.Owns("github__x") || m.Owns("read_file") {
		t.Error("Owns")
	}

	tool, err := m.Tool(ctx, "ci__get_thing")
	if err != nil {
		t.Fatal(err)
	}
	res, err := m.Call(ctx, tool, json.RawMessage(`{"id":"42"}`), false)
	if err != nil || res.Text != "thing 42" || res.IsError {
		t.Fatalf("call: %+v %v", res, err)
	}
	if d := tool.Def(); !strings.HasPrefix(d.Description, "[ci] Read a thing.") || d.Mutating {
		t.Fatalf("def %+v", d)
	}
	if ct, _ := m.Tool(ctx, "ci__create_thing"); !strings.Contains(ct.Def().Description, "approval") || !ct.Def().Mutating {
		t.Fatalf("create def %+v", ct.Def())
	}

	// Tool errors and secret-looking output.
	fail, _ := m.Tool(ctx, "ci__fail")
	if res, err := m.Call(ctx, fail, nil, false); err != nil || !res.IsError || res.Text != "it broke" {
		t.Fatalf("fail: %+v %v", res, err)
	}
	leak, _ := m.Tool(ctx, "ci__leak")
	if res, _ := m.Call(ctx, leak, nil, false); strings.Contains(res.Text, "ghp_") || !strings.Contains(res.Text, redact.Mask) {
		t.Fatalf("leak not redacted: %q", res.Text)
	}
	// The credentials are registered with the redactor.
	if s := red.String("pass s3cret-pass-123"); strings.Contains(s, "s3cret") {
		t.Fatalf("password not masked: %s", s)
	}
	if _, err := m.Tool(ctx, "ci__slow"); err == nil || !strings.Contains(err.Error(), "policy") {
		t.Fatalf("denied tool resolved: %v", err)
	}

	st := m.Status(ctx)
	if len(st) != 1 || st[0].Err != "" || st[0].Server != "fake-ci 1.2.3" || len(st[0].Hidden) != 1 || len(st[0].Tools) != 7 {
		t.Fatalf("status %+v", st)
	}
}

func TestHTTPServerErrors(t *testing.T) {
	srv := mcptest.ServeHTTP(nil, func(r *http.Request) error { return errors.New("no") })
	defer srv.Close()
	cfg := map[string]*config.MCPServer{
		"ci":   {URL: srv.URL, TimeoutSeconds: 5},
		"auth": {URL: srv.URL, Headers: map[string]string{"Authorization": "Bearer ${CREW_TEST_UNSET_TOKEN_X}"}, TimeoutSeconds: 5},
	}
	m := New(cfg, t.TempDir(), nil, nil)
	defer m.Close()
	st := m.Status(context.Background())
	if st[0].Name != "auth" || !strings.Contains(st[0].Err, "set CREW_TEST_UNSET_TOKEN_X") {
		t.Fatalf("auth: %+v", st[0])
	}
	if st[1].Err == "" {
		t.Fatalf("rejected connection should fail: %+v", st[1])
	}
	if got := m.ToolsFor(context.Background(), "dev", "developer"); len(got) != 0 {
		t.Fatal("broken servers contribute no tools")
	}
	// A call to an unreachable server is known not to have happened.
	_, err := m.Call(context.Background(), Tool{Server: "ci", Name: "create_thing", Exposed: "ci__create_thing"}, nil, false)
	if err == nil || Uncertain(err) {
		t.Fatalf("expected a not-sent error, got %v", err)
	}
}

func TestStdioServer(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("CREW_TEST_INHERITED_TOKEN", "should-not-leak-1234")
	t.Setenv("CREW_TEST_GIVEN_TOKEN", "handed-over-5678")
	cfg := map[string]*config.MCPServer{
		"fake": {Command: exe, Args: []string{"-test.run=^$"}, TimeoutSeconds: 1,
			Env: map[string]string{mcptest.EnvStdio: "1", "PASSED_TOKEN": "${CREW_TEST_GIVEN_TOKEN}"}},
	}
	red := redact.New()
	m := New(cfg, t.TempDir(), red, t.Logf)
	defer m.Close()
	ctx := context.Background()
	env, err := m.Tool(ctx, "fake__env")
	if err != nil {
		t.Fatal(err)
	}
	res, err := m.Call(ctx, env, json.RawMessage(`{"var":"CREW_TEST_INHERITED_TOKEN"}`), false)
	if err != nil || res.Text != `CREW_TEST_INHERITED_TOKEN=""` {
		t.Fatalf("secret-looking variables must not be inherited: %+v %v", res, err)
	}
	res, _ = m.Call(ctx, env, json.RawMessage(`{"var":"PASSED_TOKEN"}`), false)
	if !strings.Contains(res.Text, redact.Mask) || strings.Contains(res.Text, "handed-over") {
		t.Fatalf("a passed token reaches the server but is masked in output: %q", res.Text)
	}

	slow, _ := m.Tool(ctx, "fake__slow")
	_, err = m.Call(ctx, slow, nil, false)
	if err == nil || !strings.Contains(err.Error(), "no answer within 1s") || !Uncertain(err) {
		t.Fatalf("timeout: %v", err)
	}
	// The session survives a timeout.
	get, _ := m.Tool(ctx, "fake__get_thing")
	if res, err := m.Call(ctx, get, json.RawMessage(`{"id":"7"}`), false); err != nil || res.Text != "thing 7" {
		t.Fatalf("after timeout: %+v %v", res, err)
	}
}

// command: crew runs crew's own binary, wherever it is installed (here,
// the test binary, which serves the fake server).
func TestCrewCommandIsThisBinary(t *testing.T) {
	cfg := map[string]*config.MCPServer{
		"self": {Command: "crew", Args: []string{"-test.run=^$"}, TimeoutSeconds: 10, Env: map[string]string{mcptest.EnvStdio: "1"}},
	}
	m := New(cfg, t.TempDir(), redact.New(), t.Logf)
	defer m.Close()
	ctx := context.Background()
	get, err := m.Tool(ctx, "self__get_thing")
	if err != nil {
		t.Fatal(err)
	}
	if res, err := m.Call(ctx, get, json.RawMessage(`{"id":"7"}`), false); err != nil || res.Text != "thing 7" {
		t.Fatalf("%+v %v", res, err)
	}
}

// A server behind an access gateway answers with a redirect to its sign-in
// page. crew does not follow it, and says what to do without the gateway's
// long URL and the tokens in its query.
func TestOffsiteRedirects(t *testing.T) {
	to := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, to, http.StatusFound)
	}))
	defer srv.Close()
	t.Setenv("CREW_TEST_CF_ID", "id.access")
	t.Setenv("CREW_TEST_CF_SECRET", "cf-secret-value-123")
	status := func(s *config.MCPServer) string {
		s.URL, s.TimeoutSeconds = srv.URL, 5
		m := New(map[string]*config.MCPServer{"ci": s}, t.TempDir(), nil, nil)
		defer m.Close()
		return m.Status(context.Background())[0].Err
	}

	to = "https://team.cloudflareaccess.com/cdn-cgi/access/login/ci.example.com?kid=abc&meta=eyJsecretish"
	err := status(&config.MCPServer{})
	if !strings.HasPrefix(err, "127.0.0.1:") || !strings.Contains(err, "is behind Cloudflare Access, which sent crew to its sign-in page") || !strings.Contains(err, "header CF-Access-Client-Secret with the value ${CF_ACCESS_CLIENT_SECRET}") || strings.Contains(err, "meta=") {
		t.Fatalf("no service token: %s", err)
	}
	err = status(&config.MCPServer{Headers: map[string]string{"CF-Access-Client-Id": "${CREW_TEST_CF_ID}", "CF-Access-Client-Secret": "${CREW_TEST_CF_SECRET}"}})
	if !strings.Contains(err, "did not accept the service token") || strings.Contains(err, "cf-secret-value") {
		t.Fatalf("rejected token: %s", err)
	}

	to = "https://login.example.org/sso/start?session=tok123"
	if err := status(&config.MCPServer{}); !strings.Contains(err, "redirected crew to https://login.example.org/sso/start, another site") || strings.Contains(err, "tok123") {
		t.Fatalf("other gateway: %s", err)
	}

	// Another port is another origin.
	other := mcptest.ServeHTTP(nil, nil)
	defer other.Close()
	to = other.URL
	if err := status(&config.MCPServer{}); !strings.Contains(err, "another site") {
		t.Fatalf("other port: %s", err)
	}

	// A redirect within the server is still followed.
	mcpSrv := mcptest.NewServer(nil)
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return mcpSrv }, nil)
	moved := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/old" {
			http.Redirect(w, r, "/mcp", http.StatusPermanentRedirect)
			return
		}
		h.ServeHTTP(w, r)
	}))
	defer moved.Close()
	m := New(map[string]*config.MCPServer{"ci": {URL: moved.URL + "/old", TimeoutSeconds: 5}}, t.TempDir(), nil, nil)
	defer m.Close()
	if st := m.Status(context.Background())[0]; st.Err != "" || len(st.Tools) == 0 {
		t.Fatalf("same-site redirect: %+v", st)
	}
}

// A call that asks for images gets the server's image beside the text, which
// marks where it was; without, the image is a placeholder. Audio is always a
// placeholder.
func TestCallImages(t *testing.T) {
	srv := mcptest.ServeHTTP(nil, nil)
	defer srv.Close()
	m := New(map[string]*config.MCPServer{"studio": {URL: srv.URL, TimeoutSeconds: 10}}, t.TempDir(), nil, t.Logf)
	defer m.Close()
	ctx := context.Background()
	snap, err := m.Tool(ctx, "studio__snapshot")
	if err != nil {
		t.Fatal(err)
	}
	audio := "[audio audio/wav, 12 bytes, not shown]"

	res, err := m.Call(ctx, snap, nil, true)
	if err != nil || res.IsError {
		t.Fatalf("call: %+v %v", res, err)
	}
	want := fmt.Sprintf("frame at 1.0s\n[image 1: image/png, %d bytes, attached after this text]\n%s", len(mcptest.PNG), audio)
	if res.Text != want {
		t.Fatalf("text %q, want %q", res.Text, want)
	}
	if len(res.Images) != 1 || res.Images[0].MIMEType != "image/png" || res.Images[0].Data != base64.StdEncoding.EncodeToString(mcptest.PNG) {
		t.Fatalf("images %+v", res.Images)
	}

	res, err = m.Call(ctx, snap, nil, false)
	want = fmt.Sprintf("frame at 1.0s\n[image image/png, %d bytes, not shown]\n%s", len(mcptest.PNG), audio)
	if err != nil || res.Text != want || res.Images != nil {
		t.Fatalf("without images: %+v %v", res, err)
	}
}

// Only PNG, JPEG and WebP bytes within the size limits are passed on, under
// the type their bytes show; the rest stay placeholders.
func TestRenderImageLimits(t *testing.T) {
	img := func(mime string, data []byte) mcp.Content { return &mcp.ImageContent{MIMEType: mime, Data: data} }
	padded := func(n int) []byte {
		return append(append([]byte{}, mcptest.PNG...), make([]byte, n-len(mcptest.PNG))...)
	}
	jpeg := append([]byte{0xFF, 0xD8, 0xFF, 0xE0}, make([]byte, 60)...)

	text, imgs := render(&mcp.CallToolResult{Content: []mcp.Content{
		img("image/jpg", jpeg),                          // a wrong label: the bytes decide
		img("image/png", []byte("not an image at all")), // would fail the model request
		img("image/svg+xml", []byte("<svg/>")),
		img("image/png", padded(MaxImageBytes+1)),
	}}, true)
	if len(imgs) != 1 || imgs[0].MIMEType != "image/jpeg" {
		t.Fatalf("images %+v", imgs)
	}
	for _, w := range []string{"[image 1: image/jpeg, 64 bytes, attached after this text]",
		"[image image/png, 19 bytes, not shown: only PNG, JPEG and WebP images are passed on]",
		"[image image/svg+xml, 6 bytes, not shown: only PNG",
		fmt.Sprintf("[image image/png, %d bytes, not shown: over the size limit", MaxImageBytes+1)} {
		if !strings.Contains(text, w) {
			t.Errorf("missing %q in:\n%s", w, text)
		}
	}

	// The images of one call share a budget.
	four := padded(4 << 20)
	text, imgs = render(&mcp.CallToolResult{Content: []mcp.Content{img("image/png", four), img("image/png", four), img("image/png", four)}}, true)
	if len(imgs) != 2 || !strings.Contains(text, "[image 2: image/png") || !strings.Contains(text, "not shown: over the size limit") {
		t.Fatalf("budget: %d images\n%s", len(imgs), text)
	}

	// An image alone is not "(no output)".
	if text, imgs := render(&mcp.CallToolResult{Content: []mcp.Content{img("image/png", mcptest.PNG)}}, true); len(imgs) != 1 || !strings.HasPrefix(text, "[image 1: image/png") {
		t.Fatalf("image only: %q %d", text, len(imgs))
	}
}
