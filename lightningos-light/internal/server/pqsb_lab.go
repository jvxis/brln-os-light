package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"time"

	"github.com/go-chi/chi/v5"
)

const pqsbReturnScope = "pqsb_lab_return"

var pqsbSource = regexp.MustCompile(`^[0-9a-f]{64}:(0|[1-9][0-9]{0,9})$`)

func (s *Server) registerPQSBLab(r chi.Router) {
	node := os.Getenv("LOS_PQSB_REGTEST_NODE")
	if node != "alice" && node != "bob" && node != "charlie" {
		return
	}
	marker, err := os.ReadFile("/etc/los-regtest/LAB_ONLY")
	host, _ := os.Hostname()
	if err != nil || string(marker) != "LOS_REGTEST_ONLY\n" || host != "los-regtest" {
		return
	}

	handle := func(action string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			setNoStore(w)
			session, ok := authSessionFromContext(r.Context())
			if s.auth == nil || !s.auth.Enabled() || !ok {
				writeError(w, 403, "lab login required")
				return
			}
			args := []string{"/opt/los-regtest/pqsb.py", node, action}
			if action != "list" {
				var req struct {
					Source   string `json:"source"`
					Password string `json:"confirm_password"`
				}
				if readJSON(r, &req) != nil || !pqsbSource.MatchString(req.Source) {
					writeError(w, 400, "invalid source outpoint")
					return
				}
				if action == "return" {
					if req.Password == "" {
						writeError(w, 428, "password required")
						return
					}
					if _, err := s.auth.reauth(w, r, session.ID, req.Password, pqsbReturnScope); err != nil {
						if !errors.Is(err, errReauthRateLimited) {
							writeError(w, 401, "invalid credentials")
						}
						return
					}
				}
				args = append(args, req.Source)
			}
			ctx, cancel := context.WithTimeout(r.Context(), 110*time.Second)
			defer cancel()
			raw, err := exec.CommandContext(ctx, "/usr/bin/python3", args...).Output()
			if err != nil || !json.Valid(raw) {
				writeError(w, 409, "PQSB lab operation unavailable; refresh and check the deposit or backup")
				return
			}
			writeJSON(w, 200, json.RawMessage(raw))
		}
	}
	r.Get("/api/onchain/pqsb", handle("list"))
	r.Post("/api/onchain/pqsb/prepare", handle("prepare"))
	r.Post("/api/onchain/pqsb/return", handle("return"))
}
