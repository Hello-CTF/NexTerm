package main

import (
	"errors"
	"html"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/platform"
)

func TestStartupErrorHTMLShowsActualErrorAndDataDir(t *testing.T) {
	paths := platform.NewPaths("/tmp/nexterm-startup-error-test")
	startupErr := ipc.WrapError(ipc.CodeDBMigrate,
		"数据库迁移错误: execute migration 1 (init): SQL logic error: table asset_group already exists (1)",
		errors.New("table asset_group already exists"))
	doc := startupErrorHTML(paths, paths.LogFile, startupErr, nativeTexts["zh-CN"])
	for _, want := range []string{
		startupErr.Error(),
		paths.DataDir,
		paths.LogFile,
		"数据目录",
	} {
		if !strings.Contains(doc, want) {
			t.Errorf("startup error HTML missing %q", want)
		}
	}
}

func TestStartupErrorHTMLEscapesErrorText(t *testing.T) {
	paths := platform.NewPaths("/tmp/nexterm-startup-error-test")
	startupErr := errors.New(`<script>alert("pwned")</script>`)
	doc := startupErrorHTML(paths, paths.LogFile, startupErr, nativeTexts["zh-CN"])
	if strings.Contains(doc, `<script>alert`) {
		t.Fatal("startup error HTML contains unescaped error text")
	}
	if !strings.Contains(doc, html.EscapeString(startupErr.Error())) {
		t.Fatal("startup error HTML missing escaped error text")
	}
}

func TestStartupErrorHTMLDoesNotSpeculateAboutCause(t *testing.T) {
	paths := platform.NewPaths("/tmp/nexterm-startup-error-test")
	doc := startupErrorHTML(paths, paths.LogFile, errors.New("some failure"), nativeTexts["zh-CN"])
	for _, banned := range []string{"旧版", "版本过旧", "升级", "自动修复", "自动删除"} {
		if strings.Contains(doc, banned) {
			t.Errorf("startup error HTML must stay factual, found speculative phrase %q", banned)
		}
	}
}

func TestStartupErrorHTMLMakesNoAbsoluteDataClaim(t *testing.T) {
	paths := platform.NewPaths("/tmp/nexterm-startup-error-test")
	doc := startupErrorHTML(paths, paths.LogFile, errors.New("some failure"), nativeTexts["zh-CN"])
	for _, banned := range []string{"你的数据没有被删除或修改", "数据没有被删除", "数据未被修改", "数据未发生变化"} {
		if strings.Contains(doc, banned) {
			t.Errorf("startup error HTML makes an unverifiable absolute data claim %q", banned)
		}
	}
	for _, want := range []string{"本窗口不会尝试修复、删除或迁移", "在确认数据已备份之前"} {
		if !strings.Contains(doc, want) {
			t.Errorf("startup error HTML missing scoped no-action or backup note %q", want)
		}
	}
}

func TestStartupErrorHTMLFollowsTheSystemLanguage(t *testing.T) {
	paths := platform.NewPaths("/tmp/nexterm-startup-error-test")
	doc := startupErrorHTML(paths, paths.LogFile, errors.New("some failure"), nativeTextFor([]string{"en-US"}))
	for _, want := range []string{`lang="en"`, "NexTerm failed to start", "Data directory", "<code>" + paths.LogFile + "</code>"} {
		if !strings.Contains(doc, want) {
			t.Errorf("English startup error HTML missing %q", want)
		}
	}
	if strings.ContainsAny(doc, "数据目录启动失败") {
		t.Error("English startup error HTML still has Chinese text")
	}
}

func TestStartupErrorHTMLWithoutLogFilePointsToTerminalOutput(t *testing.T) {
	paths := platform.NewPaths("/tmp/nexterm-startup-error-test")
	text := nativeTextFor([]string{"en-US"})
	doc := startupErrorHTML(paths, "", errors.New("some failure"), text)
	if strings.Contains(doc, paths.LogFile) {
		t.Fatal("startup error HTML points at a log file that is not written")
	}
	if !strings.Contains(doc, html.EscapeString(text.StartupLogsConsole)) {
		t.Fatal("startup error HTML does not explain where logs go without a log file")
	}
}

func TestStartupErrorNamesTheOtherAppInTheSystemLanguage(t *testing.T) {
	text := nativeTexts["de"]
	doc := startupErrorHTML(platform.Paths{DataDir: "/data"}, "", errDataDirInUse, text)
	if !strings.Contains(doc, html.EscapeString(text.StartupInUse)) || strings.Contains(doc, errDataDirInUse.Error()) {
		t.Fatalf("page = %s", doc)
	}
}

func TestDesktopFrontReplacesTheAppWithTheErrorPage(t *testing.T) {
	front := &desktopFront{}
	handler := front.guard(http.NotFoundHandler())
	get := func() string {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/", nil))
		return response.Body.String()
	}
	if got := get(); got == "failed start" {
		t.Fatal("error page without an error")
	}
	page := "failed start"
	front.errorPage.Store(&page)
	if got := get(); got != page {
		t.Fatalf("page = %q", got)
	}
}
