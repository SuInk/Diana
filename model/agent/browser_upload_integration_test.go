// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

//go:build browser_integration

package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestBrowserUploadIntegration 用真 Chrome 验证三种常见的上传页：
//   - 文件框藏在漂亮按钮底下（opacity:0），模型拿到的编号是那个按钮；
//   - 不指定目标，自动找页面上收图片的文件框；
//   - 页面只有拖放区、没有文件框。
//
// 页面收到文件后把文件名、类型、字节数和 PNG 文件头写进 #r，测试照这个核对。
// go test -tags browser_integration ./model/agent -run TestBrowserUploadIntegration
func TestBrowserUploadIntegration(t *testing.T) {
	executable, err := findChromeExecutable("")
	if err != nil {
		t.Skip(err)
	}
	const report = `async function report(f){const b=new Uint8Array(await f.arrayBuffer());document.getElementById('r').textContent='got '+f.name+' '+f.type+' '+f.size+' '+String.fromCharCode(b[1],b[2],b[3]);}`
	pages := map[string]string{
		"/button": `<!doctype html><body style="margin:0">
<label style="display:inline-block;padding:16px;border:1px solid;cursor:pointer">上传图片
<input type="file" accept="image/*" style="opacity:0;position:absolute;width:1px;height:1px" onchange="report(this.files[0])"></label>
<input type="file" accept=".pdf" onchange="document.getElementById('r').textContent='wrong input'">
<p id="r">none</p><script>` + report + `</script></body>`,
		"/auto": `<!doctype html><body>
<input type="file" accept=".pdf" onchange="document.getElementById('r').textContent='wrong input'">
<input type="file" accept="image/png,image/jpeg" style="display:none" id="img" onchange="report(this.files[0])">
<p id="r">none</p><script>` + report + `</script></body>`,
		"/drop": `<!doctype html><body>
<div id="zone" style="width:300px;height:200px;border:2px dashed">拖图片到这里</div>
<p id="r">none</p><script>` + report + `
const z=document.getElementById('zone');
z.addEventListener('dragover',e=>e.preventDefault());
z.addEventListener('drop',e=>{e.preventDefault();report(e.dataTransfer.files[0]);});
</script></body>`,
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, pages[r.URL.Path])
	}))
	defer server.Close()

	endpoint := startSandboxTestChrome(t, executable)
	stub := &sandboxBrowserStub{personalBrowserStub{endpoint: endpoint}}
	base := browserToolBase{personal: stub, sandbox: true, timeout: 15 * time.Second, session: &browserSession{}, tabs: newBrowserTabRegistry()}
	upload := &BrowserUploadTool{base: base, images: fixedChatImages{image: ChatImage{Data: tinyPNG, MessageID: "m_pic"}}}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	open := func(path string) map[string]any {
		t.Helper()
		// 测试页在本机，open 的公网检查会拦（那正是线上要的），这里直接在新标签页导航。
		client, err := base.openClient(ctx, true)
		if err != nil {
			t.Fatal(err)
		}
		if err := base.load(ctx, client, server.URL+path, true); err != nil {
			t.Fatal(err)
		}
		client.Close()
		return runJSON(t, ctx, &BrowserTextTool{base: base}, map[string]any{})
	}
	want := fmt.Sprintf("got image.png image/png %d PNG", len(tinyPNG))

	page := open("/button")
	match := regexp.MustCompile(`\[(\d+)\]<label[^>]*>上传图片`).FindStringSubmatch(fmt.Sprint(page["elements"]))
	if match == nil {
		t.Fatalf("上传按钮不在编号清单里：\n%s", page["elements"])
	}
	index, _ := strconv.Atoi(match[1])
	page = runJSON(t, ctx, upload, map[string]any{"index": index})
	if !strings.Contains(fmt.Sprint(page["text"]), want) {
		t.Fatalf("按编号传图：页面是 %q，want %q", page["text"], want)
	}

	open("/auto")
	page = runJSON(t, ctx, upload, map[string]any{})
	if !strings.Contains(fmt.Sprint(page["text"]), want) {
		t.Fatalf("自动找文件框：页面是 %q，want %q（应挑收图片的那个）", page["text"], want)
	}

	open("/drop")
	page = runJSON(t, ctx, upload, map[string]any{"selector": "#zone"})
	if !strings.Contains(fmt.Sprint(page["text"]), want) {
		t.Fatalf("拖放区：页面是 %q，want %q", page["text"], want)
	}
	if uploaded, _ := page["uploaded"].(map[string]any); uploaded["via"] != "drop" || uploaded["message_id"] != "m_pic" {
		t.Fatalf("uploaded = %v", page["uploaded"])
	}
}

func runJSON(t *testing.T, ctx context.Context, tool Tool, input map[string]any) map[string]any {
	t.Helper()
	out, err := tool.Run(ctx, input)
	if err != nil {
		t.Fatalf("%s: %v", tool.Name(), err)
	}
	var page map[string]any
	if err := json.Unmarshal([]byte(out), &page); err != nil {
		t.Fatalf("%s: %v\n%s", tool.Name(), err, out)
	}
	return page
}
