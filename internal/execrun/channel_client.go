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
// Only the operator's Web Unix socket is a valid channel-management target.
type ChannelClient struct{ *remoteClient }

func NewChannelClient(target string) (*ChannelClient, error) {
	ep, err := parseServerEndpoint(target)
	if err != nil {
		return nil, err
	}
	if !ep.isUnix {
		return nil, errors.New("channel commands require the local Web Unix socket")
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
	if e.ThreadID == "" {
		detail, err := c.getProjectSummary(ctx, e.ProjectID)
		if err != nil {
			return nil, err
		}
		coord := model.IndexCoordinators(detail.Threads)[""]
		if coord == nil {
			return nil, errors.New("project has no default Coordinator")
		}
		e.ThreadID = coord.ID
	}
	var out struct {
		Binding model.ChannelBinding `json:"binding"`
	}
	err := c.doJSON(ctx, http.MethodPost, bindingPath(e.ProjectID), e, &out)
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
