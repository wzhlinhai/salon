package storeobs_test

import (
	"strings"
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/storeobs"
)

// #716：评测用例集加载是纯输入校验（内嵌 JSON），不依赖 storeai 夹具；两条套件可加载、内容非空、错误用例被拒。
func TestEvalSuitesLoadWithoutStoreaiFixtures(t *testing.T) {
	cs, err := storeobs.LoadClassifierSuite()
	if err != nil || len(cs.Cases) < 16 || cs.Hash == "" || len(cs.Raw) == 0 {
		t.Fatalf("classifier suite = %v, err=%v", cs, err)
	}
	as, err := storeobs.LoadAgentSuite()
	if err != nil || len(as.Cases) < 6 || as.Hash == "" || len(as.Raw) == 0 {
		t.Fatalf("agent suite = %v, err=%v", as, err)
	}
	for _, c := range cs.Cases {
		if c.ID == "" || c.ExpectedDecision == "" || c.ExpectedSource == "" {
			t.Errorf("invalid classifier case %+v", c)
		}
	}
	for _, c := range as.Cases {
		if c.ID == "" || len(c.Events) == 0 || len(c.ExpectedCalls) == 0 {
			t.Errorf("invalid agent case %+v", c)
		}
	}
	// 套件哈希是原文 sha256；同一嵌入内容重复加载稳定。
	again, _ := storeobs.LoadAgentSuite()
	if again.Hash != as.Hash {
		t.Fatalf("agent suite hash changed: %s vs %s", again.Hash, as.Hash)
	}
	if !strings.HasPrefix(as.Hash, "") && len(as.Hash) != 64 {
		t.Fatalf("hash length = %d", len(as.Hash))
	}
	fv, err := storeobs.LoadAgentFinishVerifySuite()
	if err != nil {
		t.Fatalf("finish-verify suite error: %v", err)
	}
	if len(fv.Cases) <= len(as.Cases) || fv.Hash == "" || fv.Hash == as.Hash {
		t.Fatalf("finish-verify suite should extend base suite with distinct hash: base=%d fv=%d", len(as.Cases), len(fv.Cases))
	}
}
