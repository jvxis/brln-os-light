package server

// Construct once before serving requests. Schema preparation belongs to
// start(), so recovery never replaces objects held by other components.
func (s *Server) initRebalance() {
	if s.db == nil || s.rebalance != nil {
		return
	}
	s.automationIntents = NewAutomationIntentService(s.db, s.logger)
	s.rebalance = NewRebalanceService(s.db, s.lnd, s.logger)
	s.rebalance.automationIntents = s.automationIntents
}
