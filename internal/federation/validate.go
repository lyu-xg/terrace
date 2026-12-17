package federation

import (
	"errors"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/lyu-xg/terrace/internal/model"
)

var instanceRE = regexp.MustCompile("^inst_[a-f0-9]{16}$")
var exchangeIDRE = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$")

// ValidExchangeIDs keeps both identifiers safe as single path segments and
// single-line fields in remote message metadata.
func ValidExchangeIDs(exchangeID, rootCorrelationID string) bool {
	return exchangeIDRE.MatchString(exchangeID) && exchangeIDRE.MatchString(rootCorrelationID)
}

func ValidInstanceID(s string) bool { return instanceRE.MatchString(s) }

func ValidSlug(s string) bool           { return model.ValidFederationSlug(s) }
func ValidApprovalTarget(s string) bool { return model.ValidFederationApprovalTarget(s) }

func ApprovalTarget(peerID, remoteAlias string) (string, error) {
	target := "federation:" + peerID + "/" + remoteAlias
	if !ValidApprovalTarget(target) {
		return "", errors.New("invalid federation approval target")
	}
	return target, nil
}

func ValidAccentColor(color string) bool { return model.ValidProjectThemeColor(color) }

// NormalizeEndpointURL preserves the reverse proxy prefix. Reject ambiguous
// paths instead of cleaning them into a different endpoint.
func NormalizeEndpointURL(raw string) (string, error) {
	invalid := errors.New("invalid federation HTTPS endpoint")
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil ||
		strings.ContainsAny(raw, "?#\\%") || strings.HasSuffix(u.Host, ":") ||
		strings.Contains(u.Path, "..") || strings.Contains(u.Path, "//") ||
		strings.Contains(u.Path+"/", "/./") || u.EscapedPath() != u.Path {
		return "", invalid
	}
	if p := u.Port(); p != "" {
		port, err := strconv.ParseUint(p, 10, 16)
		if err != nil || port == 0 {
			return "", invalid
		}
	}
	u.Host = strings.ToLower(u.Host)
	u.Path = strings.TrimSuffix(u.Path, "/")
	return u.String(), nil
}
