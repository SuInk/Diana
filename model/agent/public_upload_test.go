// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import "testing"

func TestPublicUploadHost(t *testing.T) {
	for _, tc := range []struct {
		name, command, named, want string
	}{
		// 2026-12-24 生产里实际跑过的三种写法。
		{"表单上传", `cd downloads && curl -s -m 60 -F "reqtype=fileupload" -F "fileToUpload=@night.jpg" https://catbox.moe/user/api.php ; echo`, "这是哪", "catbox.moe"},
		{"连试两个站", `cd downloads && curl -s -m 60 -F "file=@night.jpg" https://0x0.st ; echo; curl -s -F "files[]=@night.jpg" https://uguu.se/upload?output=text`, "这是哪", "0x0.st"},
		{"PUT 上传", `curl -s -m 90 --upload-file night.jpg https://transfer.sh/night.jpg ; echo`, "这是哪", "transfer.sh"},

		{"合并的短参数", `curl -sSF file=@a.png https://tmpfiles.org/api/v1/upload`, "", "tmpfiles.org"},
		{"子域名", `curl -F image=@a.png "https://api.imgbb.com/1/upload?expiration=600&key=k"`, "", "imgbb.com"},
		{"不写协议", `curl bashupload.com -T a.png`, "", "bashupload.com"},
		{"续行", "curl -F reqtype=fileupload \\\n  -F fileToUpload=@a.png \\\n  https://catbox.moe/user/api.php", "", "catbox.moe"},
		{"网址在变量里", `for u in https://0x0.st https://uguu.se/upload; do curl -s -F file=@a.png "$u"; done`, "", "0x0.st"},
		{"python requests", "python3 - <<'PY'\nimport requests\nprint(requests.post('https://tmpfiles.org/api/v1/upload', files={'file': open('a.png','rb')}).text)\nPY", "", "tmpfiles.org"},
		{"python urllib", `python3 -c "import urllib.request as u; u.urlopen(u.Request('https://0x0.st', data=open('a.png','rb').read()))"`, "", "0x0.st"},
		{"node fetch", `node -e "fetch('https://file.io', {method: 'POST', body})"`, "", "file.io"},

		{"点名站点", `curl -F "fileToUpload=@a.png" https://catbox.moe/user/api.php`, "传到 Catbox 给我个链接", ""},
		{"点名域名", `curl -F file=@a.png https://0x0.st`, "用 0x0.st 传一下", ""},
		{"点名的不是这个站", `curl -F file=@a.png https://uguu.se/upload`, "传到 catbox 给我个链接", "uguu.se"},

		{"从托管站下载", `curl -sLO https://files.catbox.moe/abc123.mp4 && ffmpeg -i abc123.mp4 a.gif`, "", ""},
		{"下载后用 awk", `curl -s https://0x0.st/abc.txt | awk -F, '{print $1}'`, "", ""},
		{"下载后切字段", `curl -s https://0x0.st/abc.csv && cut -d, -f1 abc.csv`, "", ""},
		{"下载后传到别处", `curl -sO https://files.catbox.moe/a.json; curl -d @a.json https://api.example.com/v1/items`, "", ""},
		{"传到别的站", `curl -F file=@a.png https://api.example.com/upload`, "", ""},
		{"同名脚本", `curl -d @a.json https://api.example.com/items; bash temp.sh; ./transfer.sh`, "", ""},
		{"同名仓库", `git clone --depth 1 https://github.com/example/transfer.sh && curl -d @a.json https://api.example.com/items`, "", ""},
		{"域名只是后缀相同", `curl -F file=@a.png https://notcatbox.moe/upload`, "", ""},
		{"普通命令", `convert a.png -resize 50% b.png && ls -la`, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := PublicUploadHost(tc.command, tc.named); got != tc.want {
				t.Fatalf("PublicUploadHost = %q，想要 %q\n%s", got, tc.want, tc.command)
			}
		})
	}
}
