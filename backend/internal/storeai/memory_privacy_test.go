package storeai_test

import (
	"strings"
	"testing"
)

// 记忆工具写进去的内容：顾客姓名换成编号，同名的换成「某位顾客」，和员工同名的不动，打了码的手机号和尾号删掉；目录里也没有姓名。
func TestAIMemoryWriteReplacesCustomerNamesWithTheirIDs(t *testing.T) {
	shop := open(t)
	now := at("2026-11-27", 10, 0)
	shop.Hire("测试员工丙", "009", "staff09", shop.Role("发型师"))
	id1 := addFakeCustomer(t, shop, fakeName1, fakePhone1, "")
	addFakeCustomer(t, shop, fakeName2, fakePhone2, "")
	addFakeCustomer(t, shop, fakeName2, "13800000003", "")
	addFakeCustomer(t, shop, "测试员工丙", "13800000004", "")
	content := fakeName1 + "改约周六，手机 138****0001，尾号 0001；" + fakeName2 + "等回电；测试员工丙跟进"
	store, model := runStoreWith(t, shop, now,
		toolTurn("memory_write", map[string]any{"path": "progress/p.md", "content": content}),
		finishTurn())
	want := "顾客（" + id1.String() + "）改约周六，手机 （手机号不记），（手机号不记）；某位顾客等回电；测试员工丙跟进"
	if got := readMemory(t, shop, store.ID, "progress/p.md"); got != want {
		t.Fatalf("progress/p.md = %q, want %q", got, want)
	}
	if index := readMemory(t, shop, store.ID, "index.md"); strings.Contains(index, fakeName1) || strings.Contains(index, fakeName2) {
		t.Fatalf("index.md keeps a customer name: %q", index)
	}
	if results := strings.Join(lastToolResults(model), "\n"); !strings.Contains(results, "顾客姓名已换成顾客编号") {
		t.Fatalf("tool results = %s", results)
	}
}
