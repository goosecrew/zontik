package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/goosecrew/zontik/internal/protocol"
	"github.com/goosecrew/zontik/internal/version"
)

const pollSeconds = 10

func readBody(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(v); err != nil {
		http.Error(w, "некорректный запрос", http.StatusBadRequest)
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

func (s *Server) enroll(w http.ResponseWriter, r *http.Request) {
	var req protocol.EnrollRequest
	if !readBody(w, r, &req) {
		return
	}
	// Сначала релиз, потом код: иначе одноразовый код сгорит впустую.
	release, _, ok := s.releases.Latest(req.OS, req.Arch, nil)
	if !ok {
		http.Error(w, "на сервере нет релиза агента для этой платформы", http.StatusConflict)
		return
	}
	id, token, err := s.store.Enroll(req.Code, clip(req.Hostname, 100))
	if errors.Is(err, errNotFound) {
		http.Error(w, "код неверен или устарел", http.StatusForbidden)
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	if d, err := s.store.Device(id); err == nil {
		s.event("агент", d.Name, "Компьютер подключён: "+d.Hostname)
	}
	writeJSON(w, protocol.EnrollResponse{DeviceID: id, Token: token, Release: release})
}

func (s *Server) sync(w http.ResponseWriter, r *http.Request, d Device) {
	var req protocol.SyncRequest
	if !readBody(w, r, &req) {
		return
	}
	if !version.Valid(req.Version) || len(req.Blocked) > 100 || len(req.Events) > 1000 || len(req.Used) > 100 {
		http.Error(w, "некорректный запрос", http.StatusBadRequest)
		return
	}
	for i, v := range req.Blocked {
		req.Blocked[i] = clip(v, 20)
	}
	if err := s.store.Seen(d.ID, clip(req.Hostname, 100), req.Version, req.Blocked); err != nil {
		s.fail(w, err)
		return
	}
	if d.Version != "" && d.Version != req.Version {
		s.event("агент", d.Name, "Версия агента: "+d.Version+" → "+req.Version)
	}
	if b := strings.Join(req.Blocked, ", "); b != "" && b != d.Blocked {
		s.event("агент", d.Name, "Обновление не запустилось и отменено: "+b)
	}
	for _, res := range req.Results {
		res.Error = clip(res.Error, 300)
		if err := s.store.FinishCommand(d.ID, res); err != nil {
			s.fail(w, err)
			return
		}
	}
	if len(req.Events) > 0 {
		if err := s.store.LogAgent(d, req.Events); err != nil {
			s.fail(w, err)
			return
		}
	}
	codeHash, err := s.store.ChildCodeHash()
	if err != nil {
		s.fail(w, err)
		return
	}
	userRules, err := s.saveReports(d, req.Users)
	if err != nil {
		s.fail(w, err)
		return
	}
	if len(req.Days) > 0 {
		users, err := s.store.Users(d.ID)
		if err == nil {
			err = s.store.SaveDays(d.ID, s.cleanDays(req.Days, users))
		}
		if err != nil {
			s.fail(w, err)
			return
		}
	}
	if req.Power != nil {
		if err := s.store.SavePower(d.ID, s.cleanPower(*req.Power)); err != nil {
			s.fail(w, err)
			return
		}
	}
	if err := s.store.UseVouchers(d.ID, req.Used); err != nil {
		s.fail(w, err)
		return
	}
	vouchers, err := s.store.AgentVouchers(d.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	commands, err := s.store.PendingCommands(d.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	resp := protocol.SyncResponse{PollSeconds: pollSeconds, Commands: commands, Rules: userRules, CodeHash: codeHash, Vouchers: vouchers}
	if rel, v, ok := s.releases.Latest(req.OS, req.Arch, req.Blocked); ok && version.Newer(v, req.Version) {
		resp.Update = &rel
	}
	writeJSON(w, resp)
}

func (s *Server) download(w http.ResponseWriter, r *http.Request, _ Device) {
	v := r.PathValue("version")
	if !version.Valid(v) {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	http.ServeFile(w, r, s.releases.agentPath(v))
}

func (s *Server) device(next func(http.ResponseWriter, *http.Request, Device)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok {
			http.Error(w, "нужен токен", http.StatusUnauthorized)
			return
		}
		d, err := s.store.DeviceByToken(token)
		if errors.Is(err, errNotFound) {
			http.Error(w, "устройство не подключено", http.StatusUnauthorized)
			return
		}
		if err != nil {
			s.fail(w, err)
			return
		}
		next(w, r, d)
	}
}
