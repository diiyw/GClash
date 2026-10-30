package core

import "testing"

func TestParseSubscriptionUserinfo(t *testing.T) {
	info := parseSubscriptionUserinfo("upload=1024; download=2048; total=10737418240; expire=1712345678")
	if info.Upload != 1024 || info.Download != 2048 || info.Total != 10737418240 || info.Expire != 1712345678 {
		t.Fatalf("userinfo = %#v", info)
	}
	// Missing or malformed parts must not zero out earlier ones.
	info = parseSubscriptionUserinfo("upload=5; download=; total=abc; expire")
	if info.Upload != 5 || info.Total != 0 || info.Expire != 0 {
		t.Fatalf("partial userinfo = %#v", info)
	}
	if parseSubscriptionUserinfo("") != (SubscriptionUserInfo{}) {
		t.Fatal("an empty header should parse to a zero value")
	}
}
