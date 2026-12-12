package emojinames

import "testing"

func TestOfficialNamesAndFullSequences(t *testing.T) {
	for _, tt := range []struct {
		text, emoji, english, chinese string
		version                       float64
	}{
		{"🫪🫪", "🫪", "distorted face", "变形的脸", 17.0},
		{"💊", "💊", "pill", "药丸", 0.6},
		{"👩🏽‍💻", "👩🏽‍💻", "woman technologist: medium skin tone", "", 4.0},
		{"🙂‍↔️", "🙂‍↔️", "head shaking horizontally", "", 15.1},
		{"🇨🇳", "🇨🇳", "flag: China", "旗: 中国", 0.6},
		{"❤️", "❤️", "red heart", "红心", 0.6},
		{"❤", "❤", "red heart", "红心", 0.6},
		{"1️⃣", "1️⃣", "keycap: 1", "", 0.6},
	} {
		t.Run(tt.english+tt.emoji, func(t *testing.T) {
			names, err := Find(tt.text, 32)
			if err != nil {
				t.Fatal(err)
			}
			if len(names) != 1 || names[0].Emoji != tt.emoji || names[0].English != tt.english || names[0].Chinese == "" {
				t.Fatalf("Find(%q) = %+v", tt.text, names)
			}
			if names[0].Version != tt.version {
				t.Fatalf("Version = %v, want %v", names[0].Version, tt.version)
			}
			if tt.chinese != "" && names[0].Chinese != tt.chinese {
				t.Fatalf("Chinese = %q, want %q", names[0].Chinese, tt.chinese)
			}
		})
	}
	names, err := Find("文字 ABC 123 # *", 32)
	if err != nil || len(names) != 0 {
		t.Fatalf("plain text matched: %+v, %v", names, err)
	}
	names, err = Find("🫪💊❤️", 2)
	if err != nil || len(names) != 2 {
		t.Fatalf("limit not respected: %+v, %v", names, err)
	}
}
