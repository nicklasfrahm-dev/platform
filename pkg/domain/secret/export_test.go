package secret

import "time"

// SetClock replaces the clock of the service.
func (s *Service) SetClock(now func() time.Time) {
	s.now = now
}
