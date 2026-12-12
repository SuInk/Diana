// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// ChatImage 是聊天里的一张图，交给 browser_upload 放进网页。
type ChatImage struct {
	Data      []byte
	MIME      string
	MessageID string
}

// ChatImageSource 按消息 ID 取聊天里的图片，由运行时按本轮会话注入：只认得当前会话
// 里的消息，别的群、别的私聊的图拿不到。messageID 为空时取当前消息自带的图，
// 没有再取引用的那条。
type ChatImageSource interface {
	ChatImage(ctx context.Context, messageID string, index int) (ChatImage, error)
}

// browserUploadMaxBytes 是放进网页的图片上限。图片要整段经 CDP 传进页面，
// 以图搜图站自己的上限也在这一档（SauceNAO 15 MB）。
const browserUploadMaxBytes = 15 << 20

// BrowserUploadTool 把聊天里的图片放进当前页的文件上传框，用于以图搜图这类
// 「先传一张图」的网站。
//
// 不走「点上传按钮、在文件对话框里选文件」：内置浏览器是有界面的，点下去弹的是系统
// 文件对话框，CDP 管不到；沙箱浏览器在系统沙箱里也读不到 Diana 落盘的文件。所以图片
// 以 base64 传进页面，在页面里构造 File，用 DataTransfer 塞给 <input type=file> 再
// 派发 input/change——和用户选完文件时页面收到的一样。页面上没有文件框、只有拖放区
// 的，就在目标元素上派发一次 drop。
type BrowserUploadTool struct {
	base   browserToolBase
	images ChatImageSource
}

func (t *BrowserUploadTool) Name() string { return t.base.toolPrefix + "browser_upload" }

// RepeatableCalls 见 RepeatableTool：页面没接住、换个站再传同一张图都是正常操作。
func (t *BrowserUploadTool) RepeatableCalls() bool { return true }

func (t *BrowserUploadTool) Description() string {
	return `把聊天里的一张图片放进当前页的文件上传框（等同于用户选好了文件），用于以图搜图这类要先传图的网站，如 SauceNAO、Yandex 图片。` +
		`先 open 打开网站再调它；不用先点上传按钮。传完有的站会自动开始搜，没有的再点搜索按钮。`
}

func (t *BrowserUploadTool) InputSchema() map[string]any {
	props := map[string]any{
		"message_id":  toolStringParam("图片所在消息 ID；省略时用当前消息的图，没有再用引用的那条"),
		"image_index": toolIntParam("消息里第几张图，从 1 起，默认 1"),
		"selector":    toolStringParam("上传框或拖放区的 CSS 选择器；省略时自动找页面上的上传框"),
		"tab_id":      toolStringParam("标签页 ID，来自标签页列表；省略时用当前页"),
	}
	if t.base.sandbox {
		props["index"] = toolIntParam("上传按钮或拖放区的元素编号，来自最近一次结果的 elements 清单；省略时自动找")
	}
	return toolObjectSchema(nil, props)
}

func (t *BrowserUploadTool) Run(ctx context.Context, input map[string]any) (out string, err error) {
	if t.images == nil {
		return "", errors.New("这里拿不到聊天图片")
	}
	imageIndex := intFromInput(input, "image_index", 1)
	if imageIndex < 1 {
		imageIndex = 1
	}
	image, err := t.images.ChatImage(ctx, stringFromInput(input, "message_id"), imageIndex)
	if err != nil {
		return "", err
	}
	if len(image.Data) == 0 {
		return "", errors.New("图片是空的")
	}
	if len(image.Data) > browserUploadMaxBytes {
		return "", fmt.Errorf("图片 %.1f MB，超过 %d MB 的上传上限", float64(len(image.Data))/(1<<20), browserUploadMaxBytes>>20)
	}
	mime := strings.TrimSpace(image.MIME)
	if !strings.HasPrefix(mime, "image/") {
		mime = http.DetectContentType(image.Data)
	}
	if !strings.HasPrefix(mime, "image/") {
		return "", errors.New("这条消息里的不是图片")
	}

	client, err := t.base.pageClient(ctx, false, stringFromInput(input, "tab_id"))
	if err != nil {
		return "", err
	}
	defer t.base.release(client, &err)
	if err := t.base.validatePersonalPage(ctx, client); err != nil {
		return "", err
	}

	target := browserUploadTarget{Selector: stringFromInput(input, "selector")}
	contextID := int64(0)
	if _, hasIndex := numberFromInput(input, "index"); hasIndex && t.base.sandbox {
		el, err := t.base.elementByIndex(ctx, client, intFromInput(input, "index", -1))
		if err != nil {
			return "", err
		}
		if contextID, err = client.frameContext(ctx, el.FrameID); err != nil {
			return "", errors.New("元素所在的页面已经变了，编号失效，请看最新元素清单")
		}
		target = browserUploadTarget{Point: true, X: el.LocalX, Y: el.LocalY}
	}

	expr := t.base.personalExpression(browserUploadScript(target, image.Data, mime))
	var raw json.RawMessage
	if contextID != 0 {
		raw, err = client.evaluateIn(ctx, contextID, expr)
	} else {
		raw, err = client.evaluate(ctx, expr)
	}
	if err != nil {
		return "", err
	}
	var placed struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
		Via   string `json:"via"`
		Into  string `json:"into"`
	}
	if err := json.Unmarshal(raw, &placed); err != nil {
		return "", err
	}
	if !placed.OK {
		return "", errors.New(firstNonEmptyString(placed.Error, "没能把图片放进页面"))
	}
	// 放进去之后不少站立刻提交、跳到结果页（Yandex），等页面落定再读。
	client.settle(ctx)
	result := map[string]any{
		"uploaded": map[string]any{"message_id": image.MessageID, "image_index": imageIndex, "bytes": len(image.Data), "via": placed.Via, "into": placed.Into},
	}
	if t.base.sandbox {
		return t.base.sandboxState(ctx, client, 0, result)
	}
	if err := t.base.validatePersonalPage(ctx, client); err != nil {
		return "", err
	}
	return client.pageState(ctx, result)
}

// browserUploadTarget 说明往哪儿放：元素编号换算出的 frame 内坐标、CSS 选择器，
// 或者都不给、让脚本自己找页面上的上传框。
type browserUploadTarget struct {
	Point    bool
	X, Y     float64
	Selector string
}

// browserUploadScript 在页面里还原图片并放进上传框。
//
// 找上传框的顺序：目标本身就是文件框 → 目标是 label 且关联了文件框 → 目标里面或往上
// 几层里的文件框 → 整页第一个收图片的文件框。文件框常被 opacity:0 藏在一个漂亮按钮
// 底下，模型点到、编号到的是那个按钮，所以要往里往外都找一找。
func browserUploadScript(target browserUploadTarget, data []byte, mime string) string {
	spec, _ := json.Marshal(map[string]any{
		"point":    target.Point,
		"x":        target.X,
		"y":        target.Y,
		"selector": target.Selector,
		"mime":     mime,
		"name":     "image" + browserUploadExtension(mime),
	})
	return fmt.Sprintf(`(() => {
const spec = %s;
const b64 = %s;
const bin = atob(b64);
const bytes = new Uint8Array(bin.length);
for (let i = 0; i < bin.length; i++) bytes[i] = bin.charCodeAt(i);
const file = new File([bytes], spec.name, {type: spec.mime});
const describe = (el) => {
  if (!el) return "";
  let s = el.tagName.toLowerCase();
  if (el.id) s += "#" + el.id;
  if (el.name) s += "[name=" + el.name + "]";
  return s;
};
let target = null;
if (spec.point) {
  target = document.elementFromPoint(spec.x, spec.y);
  if (!target) return {ok:false, error:"编号对应的位置上已经没有元素，请看最新元素清单"};
} else if (spec.selector) {
  target = document.querySelector(spec.selector);
  if (!target) return {ok:false, error:"selector not found"};
}
const isFile = (el) => el && el.tagName === "INPUT" && el.type === "file" && !el.disabled;
const takesImage = (el) => !el.accept || /image|\.(png|jpe?g|gif|webp|bmp)/i.test(el.accept);
let input = null;
if (target) {
  if (isFile(target)) input = target;
  if (!input && target.tagName === "LABEL" && isFile(target.control)) input = target.control;
  if (!input && target.querySelector) input = [...target.querySelectorAll("input[type=file]")].find(isFile) || null;
  for (let p = target.parentElement, depth = 0; !input && p && depth < 6; p = p.parentElement, depth++) {
    input = [...p.querySelectorAll("input[type=file]")].find(isFile) || null;
  }
}
if (!input && !target) {
  const all = [...document.querySelectorAll("input[type=file]")].filter(isFile);
  input = all.find(takesImage) || all[0] || null;
}
if (input) {
  const dt = new DataTransfer();
  dt.items.add(file);
  input.files = dt.files;
  input.dispatchEvent(new Event("input", {bubbles: true}));
  input.dispatchEvent(new Event("change", {bubbles: true}));
  return {ok:true, via:"input", into: describe(input)};
}
if (target) {
  const dt = new DataTransfer();
  dt.items.add(file);
  for (const type of ["dragenter", "dragover", "drop"]) {
    target.dispatchEvent(new DragEvent(type, {bubbles: true, cancelable: true, dataTransfer: dt}));
  }
  return {ok:true, via:"drop", into: describe(target)};
}
return {ok:false, error:"页面上没找到文件上传框；看看是不是要先点上传图片之类的按钮把它展开，或用 index/selector 指明拖放区"};
})()`, spec, jsString(base64.StdEncoding.EncodeToString(data)))
}

func browserUploadExtension(mime string) string {
	switch strings.ToLower(strings.TrimSpace(mime)) {
	case "image/jpeg":
		return ".jpg"
	case "image/gif":
		return ".gif"
	case "image/webp":
		return ".webp"
	case "image/bmp":
		return ".bmp"
	default:
		return ".png"
	}
}
