package server

import (
	"strings"
	"unicode"

	"github.com/lyu-xg/terrace/internal/model"
)

const (
	maxReplyExcerptRunes      = 1200
	fallbackReplyExcerptRunes = 300
)

type messageSummaryStore interface {
	GetThreadMessageSummary(threadID, messageID string) (*model.Message, error)
}

func (s *Server) resolveReplyTo(threadID string, ref *model.ReplyRef) (*model.ReplyRef, error) {
	if ref == nil {
		return nil, nil
	}
	messageID := strings.TrimSpace(ref.MessageID)
	if messageID == "" {
		return nil, badRequest("reply_to.message_id is required")
	}
	if ref.BlockIndex != nil && *ref.BlockIndex < 0 {
		return nil, badRequest("reply_to.block_index must be non-negative")
	}
	target := s.orch.LiveMessageSummary(threadID, messageID)
	if target == nil {
		var err error
		if summaryStore, ok := s.store.(messageSummaryStore); ok {
			target, err = summaryStore.GetThreadMessageSummary(threadID, messageID)
		} else {
			target, err = s.store.GetThreadMessage(threadID, messageID)
		}
		if err != nil {
			return nil, err
		}
	}
	if target == nil {
		return nil, badRequest("Replied message was not found in this thread")
	}
	var excerpt string
	if normalizeReplyExcerpt(target.Content, 1) != "" {
		excerpt = normalizeReplyExcerpt(ref.Excerpt, maxReplyExcerptRunes)
		if excerpt == "" {
			excerpt = normalizeReplyExcerpt(target.Content, fallbackReplyExcerptRunes)
		}
	}
	var blockIndex *int
	if ref.BlockIndex != nil {
		idx := *ref.BlockIndex
		blockIndex = &idx
	}
	return &model.ReplyRef{
		MessageID:   target.ID,
		BlockIndex:  blockIndex,
		Excerpt:     excerpt,
		AuthorLabel: replyAuthorLabel(target),
	}, nil
}

var replyLineBreaks = strings.NewReplacer(
	"\r\n", "\n",
	"\r", "\n",
	"\u0085", "\n",
	"\u2028", "\n",
	"\u2029", "\n",
)

// isBlockedFormatRune strips bidi override/isolate controls and invisible
// zero-width spacers/BOM while preserving ZWJ (U+200D) used in emoji sequences.
func isBlockedFormatRune(r rune) bool {
	switch {
	case r == '\u00ad' || r == '\u061c' || r == '\u200b' || r == '\u200e' || r == '\u200f' || r == '\u2060' || r == '\ufeff':
		return true
	case r >= '\u202a' && r <= '\u202e':
		return true
	case r >= '\u2066' && r <= '\u2069':
		return true
	default:
		return false
	}
}

func normalizeReplyExcerpt(raw string, maxRunes int) string {
	normalized := replyLineBreaks.Replace(raw)
	var b strings.Builder
	b.Grow(len(normalized))
	for _, r := range normalized {
		switch {
		case r == '\n':
			b.WriteRune('\n')
		case r == '\t':
			b.WriteRune(' ')
		case unicode.IsControl(r) || isBlockedFormatRune(r):
			continue
		default:
			b.WriteRune(r)
		}
	}
	cleaned := strings.TrimSpace(b.String())
	if strings.TrimFunc(cleaned, func(r rune) bool {
		return unicode.IsSpace(r) || r == '\u200c' || r == '\u200d'
	}) == "" {
		return ""
	}
	if maxRunes > 0 {
		cleaned = truncateRunes(cleaned, maxRunes)
		cleaned = strings.TrimRightFunc(cleaned, unicode.IsSpace)
	}
	return cleaned
}

func normalizeSingleLineLabel(raw string) string {
	var b strings.Builder
	b.Grow(len(raw))
	for _, r := range raw {
		if (unicode.IsControl(r) && !unicode.IsSpace(r)) || isBlockedFormatRune(r) {
			continue
		}
		b.WriteRune(r)
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

func truncateRunes(s string, limit int) string {
	count := 0
	for index := range s {
		if count == limit {
			return s[:index]
		}
		count++
	}
	return s
}

func replyAuthorLabel(m *model.Message) string {
	if m == nil {
		return ""
	}
	if label := normalizeSingleLineLabel(m.AuthorLabel); label != "" {
		return label
	}
	switch m.Role {
	case "user":
		return "You"
	case model.RoleChannelOutbound:
		return "Channel"
	case "assistant":
		return "Assistant"
	case "worker_report":
		return "Worker"
	case "coordinator":
		return "Coordinator"
	case "system":
		return "System"
	default:
		if role := normalizeSingleLineLabel(m.Role); role != "" {
			return role
		}
		return "Assistant"
	}
}
