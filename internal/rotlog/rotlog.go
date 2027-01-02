// Package rotlog пишет лог в файл и не даёт ему расти без конца.
package rotlog

import (
	"os"
	"sync"
)

// Max: после стольких байт лог начинается заново, прежний остаётся рядом как .old.
const Max = 5 << 20

// File хранит текущий лог и один предыдущий.
type File struct {
	Path string

	mu   sync.Mutex
	f    *os.File
	size int64
}

func (l *File) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f != nil && l.size+int64(len(p)) > Max {
		l.f.Close()
		l.f = nil
		os.Rename(l.Path, l.Path+".old")
	}
	if l.f == nil {
		f, err := os.OpenFile(l.Path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			return 0, err
		}
		l.f, l.size = f, 0
		if st, err := f.Stat(); err == nil {
			l.size = st.Size()
		}
	}
	n, err := l.f.Write(p)
	l.size += int64(n)
	return n, err
}

func (l *File) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f == nil {
		return nil
	}
	err := l.f.Close()
	l.f = nil
	return err
}
