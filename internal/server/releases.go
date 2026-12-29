package server

import (
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/goosecrew/zontik/internal/device"
	"github.com/goosecrew/zontik/internal/signing"
	"github.com/goosecrew/zontik/internal/version"
)

// Releases раздаёт релизы из каталога <версия>/{manifest.json,zontik-agent.exe}.
// Чтобы опубликовать релиз, достаточно положить туда новую папку.
type Releases string

func (r Releases) agentPath(v string) string {
	return filepath.Join(string(r), v, device.AgentExe)
}

// Latest выбирает самый новый полностью скопированный релиз для платформы.
func (r Releases) Latest(goos, arch string, skip []string) (signing.Signed, string, bool) {
	var best signing.Signed
	var bestVersion string
	entries, _ := os.ReadDir(string(r))
	skipped := map[string]bool{}
	for _, v := range skip {
		skipped[v] = true
	}
	for _, e := range entries {
		v := e.Name()
		if !version.Valid(v) || skipped[v] || (bestVersion != "" && !version.Newer(v, bestVersion)) {
			continue
		}
		b, err := os.ReadFile(filepath.Join(string(r), v, device.ManifestFile))
		if err != nil {
			continue
		}
		var s signing.Signed
		if json.Unmarshal(b, &s) != nil {
			continue
		}
		m, err := s.Unverified()
		if err != nil || m.Version != v || m.OS != goos || m.Arch != arch {
			continue
		}
		if st, err := os.Stat(r.agentPath(v)); err != nil || st.Size() != m.Size {
			continue
		}
		best, bestVersion = s, v
	}
	return best, bestVersion, bestVersion != ""
}
