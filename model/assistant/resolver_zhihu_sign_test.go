// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"crypto/md5"
	"encoding/hex"
	"strings"
	"testing"
)

// 向量是在浏览器里用知乎网页包的签名函数、固定 iv 算出来的结果。
func TestZhihuSignDigestMatchesBrowser(t *testing.T) {
	vectors := []struct{ digest, iv, want string }{
		{"5d41402abc4b2a76b9719d911017c592", "b24dc6e77f513068a279e14d1b3742ef", "XwuJgK6r0HNPVWSua1OxaPKtQh5O7UqKs5i5M4wfDl2opiKJyqHH0/q3F9ZyJyXu"},
		{"8f388c56fbe809e7770fb2b82327778d", "6e6df0f9548404a5a115639c36fa7012", "3tSUY+k1hmb/UMWCdpWuoD/WHj92YtF6Mw5JrIxuS1O/eBQjan4qvrMfRkoeeya2"},
		{"00000000000000000000000000000000", "8a445c9e4b53250a6e793f65e6efd4d8", "fB4iJ7w=jL0NCFUr/2QGm=mVrq2j1TU19hr2UT/9OKTAVg7l=9UH7fUMUwRBSFX0"},
		{"ffffffffffffffffffffffffffffffff", "5eccd2761a0f10e2c760360d7fca6de5", "61SCKdVDfXwe/1LZnxTBt3H/Uq01nuwf64CzFZunpYbywBN=yILIOmjRYWfUkKuZ"},
	}
	for _, v := range vectors {
		iv, _ := hex.DecodeString(v.iv)
		if got := zhihuSignDigest(v.digest, iv); got != zhihuSignPrefix+v.want {
			t.Errorf("zhihuSignDigest(%s) = %s, want %s", v.digest, got, v.want)
		}
	}
}

func TestZhihuSignBlockMatchesBrowser(t *testing.T) {
	out := make([]byte, 16)
	zhihuSignBlock(out, make([]byte, 16), &zhihuSignRoundKeys)
	if got := hex.EncodeToString(out); got != "a8dfd4b11fd37a1b753f554aca5b6cb7" {
		t.Fatalf("zero block = %s", got)
	}
}

func TestZhihuSignShape(t *testing.T) {
	a := zhihuSign("/api/v4/articles/1", "dc0")
	b := zhihuSign("/api/v4/articles/1", "dc0")
	if !strings.HasPrefix(a, zhihuSignPrefix) || len(a) != len(zhihuSignPrefix)+64 || a == b {
		t.Fatalf("signatures = %q / %q", a, b)
	}
}

// openZhihuSign 反解签名，返回被加密的 md5 尾段；桩服务器用它核对签名覆盖的 path。
func openZhihuSign(t *testing.T, sig string) string {
	t.Helper()
	body, ok := strings.CutPrefix(sig, zhihuSignPrefix)
	if !ok {
		t.Fatalf("signature %q has no prefix", sig)
	}
	bits := make([]byte, 0, len(body)*6)
	for p := 0; p < len(body); p++ {
		v := byte(strings.IndexByte(zhihuSignAlpha, body[p])) ^ zhihuSignMask[p%16]
		for k := 5; k >= 0; k-- {
			bits = append(bits, v>>k&1)
		}
	}
	raw := make([]byte, len(bits)/8)
	for i := range raw {
		var b byte
		for j := 0; j < 8; j++ {
			b |= bits[i*8+j] << j
		}
		raw[len(raw)-1-i] = b
	}
	raw = raw[:len(raw)-len(raw)%16]
	var reversed [32]uint32
	for i, key := range zhihuSignRoundKeys {
		reversed[31-i] = key
	}
	var plain []byte
	chain := raw[:16]
	for off := 16; off < len(raw); off += 16 {
		block := make([]byte, 16)
		zhihuSignBlock(block, raw[off:off+16], &reversed)
		for i := range block {
			block[i] ^= chain[i]
		}
		plain = append(plain, block...)
		chain = raw[off : off+16]
	}
	if len(plain) == 0 {
		t.Fatalf("signature %q too short", sig)
	}
	return string(plain[:len(plain)-int(plain[len(plain)-1])])
}

func TestZhihuSignRoundTrip(t *testing.T) {
	path, dc0 := "/api/v4/answers/1?include=content%2Cvoteup_count", "AAA=|1"
	sum := md5.Sum([]byte(zhihuZse93 + "+" + path + "+" + dc0))
	if got, want := openZhihuSign(t, zhihuSign(path, dc0)), hex.EncodeToString(sum[:])[14:]; got != want {
		t.Fatalf("round trip = %q, want %q", got, want)
	}
}
