package core

import "testing"

func TestRunSafelyRecoversPanic(t *testing.T) {
	if !runSafely("test.panic", func() { panic("boom") }) {
		t.Fatal("runSafely 应拦截 panic 并返回 true")
	}
	executed := false
	if runSafely("test.ok", func() { executed = true }) {
		t.Fatal("正常执行不应报告 panic")
	}
	if !executed {
		t.Fatal("runSafely 应正常执行传入函数")
	}
}
