package server

import (
	"context"
	"errors"
	"time"
)

func (s *Server) initAutofee() {
	if s.db == nil || s.autofee != nil {
		return
	}
	s.autofee = NewAutofeeService(s.db, s.lnd, s.notifier, serverHTLCFailedProvider{s: s}, s.logger)
	s.autofee.rebalance = s.rebalance
	s.autofee.automationIntents = s.automationIntents
}

func (s *Server) startAutofee(parent context.Context) error {
	if s.startup.rebalance.pending.Load() {
		return errors.New("waiting for automation interlock and rebalance")
	}
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	if err := s.autofee.EnsureSchema(ctx); err != nil {
		return err
	}
	if err := parent.Err(); err != nil {
		return err
	}
	s.autofee.Start()
	return nil
}

func (s *Server) autofeeService() (*AutofeeService, string) {
	if s.autofee == nil || s.startup.autofee.pending.Load() {
		return nil, "autofee unavailable"
	}
	return s.autofee, ""
}
