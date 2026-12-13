package protocol

import (
	"encoding/base64"
	"sync"
	"testing"
	"time"
)

func TestIsBYOMSyntheticThoughtSignature(t *testing.T) {
	for _, raw := range []string{"agy-anthropic-sig-v1:x", "agy-raw-sig-v1:x"} {
		if !IsBYOMSyntheticThoughtSignature(base64.StdEncoding.EncodeToString([]byte(raw))) {
			t.Errorf("did not recognize %q", raw)
		}
	}
	for _, sig := range []string{PlaceholderThoughtSignature, "", base64.StdEncoding.EncodeToString([]byte("native-gemini")), "not base64"} {
		if IsBYOMSyntheticThoughtSignature(sig) {
			t.Errorf("unexpected synthetic match for %q", sig)
		}
	}
}

func TestReplayCacheBoundsTTLAndCopy(t *testing.T) {
	c := NewReplayCache(1, 64, 15*time.Millisecond)
	src := []byte("one")
	c.put("a", src)
	src[0] = 'X'
	if string(c.get("a")) != "one" {
		t.Fatal("cache did not copy on put")
	}
	got := c.get("a")
	got[0] = 'Y'
	if string(c.get("a")) != "one" {
		t.Fatal("cache did not copy on get")
	}
	c.put("b", []byte("two"))
	if c.get("a") != nil || string(c.get("b")) != "two" {
		t.Fatal("entry bound/LRU not enforced")
	}
	time.Sleep(20 * time.Millisecond)
	if c.get("b") != nil {
		t.Fatal("expired entry remained")
	}
	c = NewReplayCache(10, 3, time.Hour)
	c.put("big", []byte("four"))
	if c.get("big") != nil {
		t.Fatal("byte bound not enforced")
	}
}

func TestReplayCacheDeepCopyAndConcurrency(t *testing.T) {
	c := NewReplayCache(128, 1<<20, time.Hour)
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				key := string(rune('a' + i))
				c.put(key, []byte("data"))
				_ = c.get(key)
				c.storeThinking(key, "sig")
				_ = c.lookupThinking(key)
			}
		}(i)
	}
	wg.Wait()
}
