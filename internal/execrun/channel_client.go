package execrun

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"

	"github.com/lyu-xg/terrace/internal/model"
)

// ChannelClient uses the same unauthenticated transport as exec --server.
// Management accepts local Web and dedicated operator Unix sockets.
type ChannelClient struct{ *remoteClient }

func NewChannelClient(target string) (*ChannelClient, error) {
	ep, err := parseServerEndpoint(target)
	if err != nil {
		return nil, err
	}
	if !ep.isUnix {
		return nil, errors.New("channel commands require a local Unix socket")
	}
	client := newRemoteClient(ep)
	// A redirect can turn a PATCH or DELETE into a successful collection GET.
	// An operator command needs the response from the requested binding route.
	client.httpClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &ChannelClient{client}, nil
}

func bindingPath(project string) string {
	return "/api/projects/" + url.PathEscape(project) + "/channel-bindings"
}

func (c *ChannelClient) Inventory(ctx context.Context, project string) (model.ChannelInventory, error) {
	path := "/api/channel-bindings"
	if project != "" {
		path = bindingPath(project)
	}
	var out model.ChannelInventory
	err := c.doJSON(ctx, http.MethodGet, path, nil, &out)
	return out, err
}

func (c *ChannelClient) Bind(ctx context.Context, e model.ChannelBindEntry) (*model.ChannelBinding, error) {
	var out struct {
		Binding model.ChannelBinding `json:"binding"`
	}
	err := c.doJSON(ctx, http.MethodPost, bindingPath(e.ProjectID), e, &out)
	// Older Web servers require the default Coordinator ID on single binds.
	var api *serverAPIError
	if e.ThreadID == "" && errors.As(err, &api) && api.Status == http.StatusBadRequest && api.Detail == model.ErrChannelInput.Error()+": select a Coordinator in this project" {
		summary, err := c.getProjectSummary(ctx, e.ProjectID)
		if err != nil {
			return nil, err
		}
		coord := model.IndexCoordinators(summary.Threads)[""]
		if coord == nil || coord.ID == "" {
			return nil, errors.New("project has no default Coordinator")
		}
		e.ThreadID = coord.ID
		return c.Bind(ctx, e)
	}
	return &out.Binding, err
}

func (c *ChannelClient) Configure(ctx context.Context, project, id string, patch map[string]any) error {
	return c.doJSON(ctx, http.MethodPatch, bindingPath(project)+"/"+url.PathEscape(id), patch, nil)
}

func (c *ChannelClient) Disable(ctx context.Context, project, id string) error {
	return c.doJSON(ctx, http.MethodDelete, bindingPath(project)+"/"+url.PathEscape(id), nil, nil)
}

func (c *ChannelClient) Apply(ctx context.Context, entries []model.ChannelBindEntry, dryRun bool) ([]model.ChannelPlanResult, error) {
	var out struct {
		Results []model.ChannelPlanResult `json:"results"`
	}
	err := c.doJSON(ctx, http.MethodPost, "/api/channel-bindings/apply", map[string]any{"bindings": entries, "dry_run": dryRun}, &out)
	var api *serverAPIError
	if errors.As(err, &api) && (api.Status == 400 || api.Status == 409) {
		_ = json.Unmarshal(api.body, &out)
	}
	return out.Results, err
}

func (c *ChannelClient) AutoBind(ctx context.Context, adapter, method string, p *model.AutoBindPolicy) (*model.AutoBindPolicy, error) {
	var out struct {
		Policy *model.AutoBindPolicy `json:"policy"`
	}
	var body any
	if p != nil {
		body = p
	}
	err := c.doJSON(ctx, method, "/api/channel-autobind/"+url.PathEscape(adapter), body, &out)
	return out.Policy, err
}

func (c *ChannelClient) SendChannelOutbound(ctx context.Context, input model.ChannelOutboundInput) (model.ChannelOutboundResult, error) {
	var out model.ChannelOutboundResult
	err := c.doJSON(ctx, http.MethodPost, "/api/channels/outbound/send", input, &out)
	return out, err
}
func (c *ChannelClient) RecordChannelOutbound(ctx context.Context, input model.ChannelOutboundInput) (model.ChannelOutboundResult, error) {
	var out model.ChannelOutboundResult
	err := c.doJSON(ctx, http.MethodPost, "/api/channels/outbound/record", input, &out)
	return out, err
}

func (c *ChannelClient) ChannelAlerts(ctx context.Context, project string, unacked bool, ack string) ([]model.ChannelOpsAlert, error) {
	path := "/api/projects/" + url.PathEscape(project) + "/channel-ops-alerts"
	if ack != "" {
		return nil, c.doJSON(ctx, http.MethodPost, path+"/"+url.PathEscape(ack)+"/ack", struct{}{}, nil)
	}
	if unacked {
		path += "?unacked=true"
	}
	var result struct {
		Alerts []model.ChannelOpsAlert `json:"alerts"`
	}
	err := c.doJSON(ctx, http.MethodGet, path, nil, &result)
	return result.Alerts, err
}
