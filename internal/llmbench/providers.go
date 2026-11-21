package llmbench

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
)

// Providers routes "<provider>:<model>" IDs to the client of that provider.
type Providers struct {
	order   []string
	hidden  map[string]bool
	clients map[string]*Client
}

// NewProviders builds one client per configured provider.
func NewProviders(ps []Provider) *Providers {
	p := &Providers{clients: map[string]*Client{}, hidden: map[string]bool{}}
	for _, pr := range ps {
		p.order = append(p.order, pr.Name)
		p.hidden[pr.Name] = pr.Hidden
		p.clients[pr.Name] = NewClient(pr.BaseURL, pr.APIKey)
	}
	return p
}

// Client returns the named provider's client.
func (p *Providers) Client(name string) (*Client, bool) {
	c, ok := p.clients[name]
	return c, ok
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

// ListModels returns qualified model IDs from every reachable, visible provider, plus one warning per
// unreachable provider. Combos are left out: benchmarking them would only re-test the models inside them.
func (p *Providers) ListModels(ctx context.Context) ([]string, []string) {
	type res struct {
		ids []string
		err error
	}
	var visible []string
	for _, name := range p.order {
		if !p.hidden[name] {
			visible = append(visible, name)
		}
	}
	out := make([]res, len(visible))
	var wg sync.WaitGroup
	for i, name := range visible {
		wg.Add(1)
		go func() {
			defer wg.Done()
			infos, err := p.clients[name].ListModelInfo(ctx)
			var ids []string
			for _, m := range infos {
				if m.OwnedBy != "combo" {
					ids = append(ids, m.ID)
				}
			}
			sort.Strings(ids)
			out[i] = res{ids, err}
		}()
	}
	wg.Wait()
	var ids, warns []string
	for i, name := range visible {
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

// JudgeModels lists the models that can be used as a judge: every provider, hidden ones included, and
// combos too (a combo is a valid ordered fallback list). Providers that cannot be reached are reported
// separately instead of dropping their models silently.
func (p *Providers) JudgeModels(ctx context.Context) ([]string, map[string]string) {
	if p == nil {
		return nil, nil
	}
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
			infos, err := p.clients[name].ListModelInfo(ctx)
			var ids []string
			for _, m := range infos {
				ids = append(ids, m.ID)
			}
			sort.Strings(ids)
			out[i] = res{ids, err}
		}()
	}
	wg.Wait()
	var ids []string
	errs := map[string]string{}
	for i, name := range p.order {
		if out[i].err != nil {
			errs[name] = out[i].err.Error()
			continue
		}
		for _, id := range out[i].ids {
			ids = append(ids, name+":"+id)
		}
	}
	return ids, errs
}

// Chat sends a non-streamed request to the provider named in the qualified model ID.
func (p *Providers) Chat(ctx context.Context, id, system, prompt string, maxTokens int) (Answer, error) {
	c, model, err := p.Resolve(id)
	if err != nil {
		return Answer{}, err
	}
	return c.Chat(ctx, model, system, prompt, maxTokens)
}
