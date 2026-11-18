package llmbench

import (
	"context"
	"sync"
)

// CheckModels pings every model through its provider before a run. It returns the models that answered, in
// their original order, and a result for each one that did not; step is called after each ping.
func CheckModels(ctx context.Context, providers *Providers, models []string, step func(HealthResult)) ([]string, []HealthResult) {
	results := make([]HealthResult, len(models))
	var mu sync.Mutex
	pool(ctx, len(models), pingWorkers, func(i int) {
		r := HealthResult{Model: models[i]}
		c, name, err := providers.Resolve(models[i])
		if err == nil {
			r.Secs, err = c.Ping(ctx, name, pingTimeout)
		}
		r.OK = err == nil
		if err != nil {
			r.Err = err.Error()
		}
		results[i] = r
		if step != nil {
			mu.Lock()
			step(r)
			mu.Unlock()
		}
	})
	var ok []string
	var down []HealthResult
	for i, r := range results {
		switch {
		case r.OK:
			ok = append(ok, models[i])
		case r.Model != "":
			down = append(down, r)
		}
	}
	return ok, down
}
