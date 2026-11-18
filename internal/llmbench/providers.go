package llmbench

import (
	"context"
	"fmt"
	"strings"
	"sync"
)

// Providers routes "<provider>:<model>" IDs to the client of that provider.
type Providers struct {
	order   []string
	clients map[string]*Client
}

// NewProviders builds one client per configured provider.
func NewProviders(ps []Provider) *Providers {
	p := &Providers{clients: map[string]*Client{}}
	for _, pr := range ps {
		p.order = append(p.order, pr.Name)
		p.clients[pr.Name] = NewClient(pr.BaseURL, pr.APIKey)
	}
	return p
}

// Resolve splits a qualified model ID into the provider client and the provider's own model ID.
func (p *Providers) Resolve(id string) (*Client, string, error) {
	name, model, ok := strings.Cut(id, ":")
	if !ok || model == "" {
		return nil, "", fmt.Errorf("model %q must be <provider>:<model>", id)
	}
	c, ok := p.clients[name]
	if !ok {
		return nil, "", fmt.Errorf("unknown provider %q", name)
	}
	return c, model, nil
}

// ListModels returns qualified model IDs from every reachable provider, plus one warning per unreachable provider.
func (p *Providers) ListModels(ctx context.Context) ([]string, []string) {
	type res struct {
		ids []string
		err error
	}
	out := make([]res, len(p.order))
	var wg sync.WaitGroup
	for i, name := range p.order {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ids, err := p.clients[name].ListModels(ctx)
			out[i] = res{ids, err}
		}()
	}
	wg.Wait()
	var ids, warns []string
	for i, name := range p.order {
		if out[i].err != nil {
			warns = append(warns, fmt.Sprintf("%s unreachable: %v", name, out[i].err))
			continue
		}
		for _, id := range out[i].ids {
			ids = append(ids, name+":"+id)
		}
	}
	return ids, warns
}

// Chat sends a non-streamed request to the provider named in the qualified model ID.
func (p *Providers) Chat(ctx context.Context, id, system, prompt string, maxTokens int) (Answer, error) {
	c, model, err := p.Resolve(id)
	if err != nil {
		return Answer{}, err
	}
	return c.Chat(ctx, model, system, prompt, maxTokens)
}
