package model

import "os"

func SVPID() string { return os.Getenv("TERRACE_SVP_THREAD") }

func (t *Thread) IsSVP() bool {
	return t != nil && t.ID != "" && t.ID == SVPID() && t.Role == "coordinator" && t.ChannelMode == "" && t.Status != "resolved"
}
