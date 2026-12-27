package storage

import "time"

// SetMetricsObserver binds the optional application metrics observer during
// composition, before the store begins serving requests. Each observation
// describes one complete storage operation, including transaction cleanup.
func (s *Rooms) SetMetricsObserver(observer func(string, time.Duration, error)) {
	s.metricsObserver = observer
}

func (s *Rooms) observeStorage(operation string, since time.Time, result *error) {
	if s.metricsObserver != nil {
		s.metricsObserver(operation, time.Since(since), *result)
	}
}
