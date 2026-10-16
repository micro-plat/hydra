package nfs

import (
	"strings"
	"testing"
)

//TestReplaceNotInit 未初始化时 Replace 应返回包含「未初始化」的错误
func TestReplaceNotInit(t *testing.T) {
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("不应panic: %v", r)
		}
	}()
	old := currentModule
	currentModule = nil
	defer func() { currentModule = old }()

	_, err := Replace("a.txt", []byte("x"), "s", "u")
	if err == nil {
		t.Fatalf("currentModule==nil 时 Replace 应返回错误")
	}
	if !strings.Contains(err.Error(), "未初始化") {
		t.Fatalf("错误信息应包含「未初始化」, 实际: %v", err)
	}
}
