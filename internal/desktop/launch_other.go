//go:build !windows

package desktop

func NewLauncher(string) Launcher { return nil }
