// Package testdir даёт тестам временную папку, которую не ломает антивирус.
package testdir

import (
	"os"
	"testing"
	"time"
)

// New работает как t.TempDir, но при уборке даёт антивирусу время отпустить
// файлы. Если файл так и остался занят, значит, его забыли закрыть.
func New(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "zontik-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for end := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
			err := os.RemoveAll(dir)
			if err == nil {
				return
			}
			if time.Now().After(end) {
				t.Errorf("папка не удаляется: %v", err)
				return
			}
		}
	})
	return dir
}
