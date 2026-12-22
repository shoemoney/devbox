package hub

import "io"

// AddMetrics appends fn's Prometheus text to /metrics. Call before serving.
func (s *Server) AddMetrics(fn func(io.Writer)) { s.extraMetrics = append(s.extraMetrics, fn) }
