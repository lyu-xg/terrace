package server

import (
	"net/http"
	"strconv"
)

func (s *Server) tasksOverview(_ http.ResponseWriter, r *http.Request) (any, error) {
	limit := 15
	if raw := r.URL.Query().Get("limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > 50 {
			return nil, badRequest("Overview limit must be between 1 and 50")
		}
		limit = parsed
	}

	activities := s.orch.ActiveThreadActivities()
	extraRunningIDs := make([]string, 0, len(activities))
	for threadID := range activities {
		extraRunningIDs = append(extraRunningIDs, threadID)
	}

	overview, err := s.store.TasksOverview(limit, extraRunningIDs)
	if err != nil {
		return nil, err
	}
	for i := range overview.Running {
		act := activities[overview.Running[i].ThreadID]
		if len(act) == 0 {
			continue
		}
		if tool, ok := act["current_tool"].(string); ok {
			overview.Running[i].CurrentTool = tool
		}
		if preview, ok := act["live_preview"].(string); ok {
			overview.Running[i].LivePreview = preview
		}
	}
	return overview, nil
}
