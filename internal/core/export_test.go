package core

// Busy reports whether a turn holds the pipeline. A turn publishes its
// outcome before it releases the pipeline, so tests that speak next wait for
// both.
func (p *Pipeline) Busy() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.busy != 0
}
