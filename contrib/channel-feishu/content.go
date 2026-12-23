package main

import (
	"cmp"
	"encoding/json"
	"maps"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

type mentionNames map[string]string

func (n *mentionNames) add(key, name string) {
	if key == "" || name == "" {
		return
	}
	if *n == nil {
		*n = make(mentionNames)
	}
	(*n)[key] = name
}

var addressedUserToken = regexp.MustCompile(`@_user_[0-9]+\b`)
var mentionAllToken = regexp.MustCompile(`@_all(?:$|[^A-Za-z0-9_])`)
var mentionToken = regexp.MustCompile(`@_user_[0-9]+`)

func (n mentionNames) expand(text string) string {
	if len(n) == 0 {
		return text
	}
	return mentionToken.ReplaceAllStringFunc(text, func(key string) string {
		if name := n[key]; name != "" {
			return "@" + name
		}
		return key
	})
}

type messageBody struct {
	Text, Title string
	Image       string `json:"image_key"`
	File        string `json:"file_key"`
	Name        string `json:"file_name"`
	Content     [][]struct {
		Tag, Text, Href string
		Image           string `json:"image_key"`
		File            string `json:"file_key"`
		Emoji           string `json:"emoji_type"`
		UserID          string `json:"user_id"`
		UserName        string `json:"user_name"`
	}
}

// Received posts usually contain title/content directly. For a multilingual
// post choose one rendition deterministically so text and media appear once.
func localizedPost(content string) messageBody {
	var locales map[string]json.RawMessage
	if err := json.Unmarshal([]byte(content), &locales); err != nil {
		return messageBody{}
	}
	keys := append([]string{"zh_cn", "en_us"}, slices.Sorted(maps.Keys(locales))...)
	for _, k := range keys {
		var v messageBody
		if raw := locales[k]; raw != nil && json.Unmarshal(raw, &v) == nil && (v.Title != "" || len(v.Content) > 0) {
			return v
		}
	}
	return messageBody{}
}

// A broadcast can appear only in the message body. Other at nodes without
// identity metadata still address someone, even though we cannot identify whom.
func contentMentions(kind, content string, resolved map[string]bool) (unresolved, broadcast bool) {
	if kind != "text" && kind != "post" {
		return false, false
	}
	var v messageBody
	if json.Unmarshal([]byte(content), &v) != nil {
		return false, false
	}
	if kind == "text" {
		for _, key := range addressedUserToken.FindAllString(v.Text, -1) {
			if !resolved[key] {
				unresolved = true
				break
			}
		}
		return unresolved, mentionAllToken.MatchString(v.Text)
	}
	if v.Content != nil {
		return v.atMentions(resolved)
	}
	// Display chooses one locale, but a recipient may see another rendition.
	var locales map[string]messageBody
	if json.Unmarshal([]byte(content), &locales) == nil {
		for _, post := range locales {
			unknown, all := post.atMentions(resolved)
			unresolved = unresolved || unknown
			broadcast = broadcast || all
		}
	}
	return unresolved, broadcast
}

func (v messageBody) atMentions(resolved map[string]bool) (unresolved, broadcast bool) {
	for _, row := range v.Content {
		for _, n := range row {
			switch n.Tag {
			case "at":
				if n.UserID == "all" || n.UserID == "@_all" {
					broadcast = true
				} else if !resolved[n.UserID] {
					unresolved = true
				}
			case "text":
				broadcast = broadcast || mentionAllToken.MatchString(n.Text)
			}
		}
	}
	return unresolved, broadcast
}

func messageContent(kind, content string, names mentionNames) (string, []resource) {
	if kind == "interactive" {
		return cardText(content, names), nil
	}
	var v messageBody
	if err := json.Unmarshal([]byte(content), &v); err != nil {
		return "[invalid " + kind + " content]", nil
	}
	switch kind {
	case "text":
		if strings.TrimSpace(v.Text) != "" {
			return names.expand(v.Text), nil
		}
	case "image":
		if v.Image != "" {
			return "[image]", []resource{{v.Image, "image", "image"}}
		}
	case "file", "audio", "media":
		if v.File != "" {
			if v.Name == "" {
				v.Name = kind + ".bin"
			}
			return "[" + kind + "]", []resource{{v.File, "file", v.Name}}
		}
	case "post":
		if v.Title == "" && v.Content == nil {
			v = localizedPost(content)
		}
		return v.post(names)
	}
	return "[" + kind + "]", nil
}

func (v messageBody) post(names mentionNames) (string, []resource) {
	var lines []string
	var files []resource
	if v.Title != "" {
		lines = append(lines, v.Title)
	}
	for _, row := range v.Content {
		var line strings.Builder
		for _, node := range row {
			switch node.Tag {
			case "img":
				line.WriteString("[image]")
				if node.Image != "" {
					files = append(files, resource{node.Image, "image", "image"})
				}
			case "media":
				line.WriteString("[video]")
				if node.File != "" {
					files = append(files, resource{node.File, "file", "video.bin"})
				}
			case "emotion":
				if node.Emoji == "" {
					line.WriteString("[emotion]")
				} else {
					line.WriteString("[" + node.Emoji + "]")
				}
			case "at":
				if name := names[node.UserID]; name != "" {
					line.WriteString("@" + name)
				} else if node.UserName != "" {
					line.WriteString("@" + node.UserName)
				} else if strings.HasPrefix(node.UserID, "@") {
					line.WriteString(node.UserID)
				} else {
					line.WriteString("@" + node.UserID)
				}
			case "a":
				line.WriteString(node.Text + " (" + node.Href + ")")
			default:
				line.WriteString(node.Text)
			}
		}
		lines = append(lines, line.String())
	}
	text := strings.Join(lines, "\n")
	if strings.TrimSpace(text) == "" {
		text = "[post]"
	}
	return text, files
}

const cardTextLimit = 4096

// Received cards use rows of inline nodes. Authored cards use blocks in
// elements (v1) or body.elements (v2). Visit only visible fields in display
// order, never action payloads, IDs, or style metadata.
func cardText(content string, names mentionNames) string {
	var card map[string]any
	if json.Unmarshal([]byte(content), &card) != nil {
		return "[interactive]"
	}
	var out strings.Builder
	write := func(text, sep string) {
		for line := range strings.SplitSeq(text, "\n") {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			if out.Len() > 0 {
				out.WriteString(sep)
			}
			out.WriteString(line[:min(len(line), cardTextLimit+1-out.Len())])
			if out.Len() > cardTextLimit {
				return
			}
			sep = "\n"
		}
	}
	var visit func(any, int, string)
	visit = func(node any, depth int, sep string) {
		if depth > 16 || out.Len() > cardTextLimit {
			return
		}
		switch v := node.(type) {
		case string:
			write(names.expand(v), sep)
		case []any:
			for _, child := range v {
				if row, ok := child.([]any); ok {
					// A received row is one line, even with several links or mentions.
					start := out.Len()
					for _, part := range row {
						separator := "\n"
						if out.Len() > start {
							separator = " "
						}
						visit(part, depth+2, separator)
					}
				} else {
					visit(child, depth+1, sep)
				}
			}
		case map[string]any:
			str := func(key string) string {
				s, _ := v[key].(string)
				return strings.TrimSpace(s)
			}
			switch str("tag") {
			case "at":
				id := str("user_id")
				name := cmp.Or(names[id], str("user_name"), str("text"), id)
				if name != "" {
					write("@"+strings.TrimPrefix(names.expand(name), "@"), sep)
				}
				return
			case "a":
				text, href := names.expand(str("text")), str("href")
				if text != "" && href != "" && text != href {
					text += " (" + href + ")"
				}
				write(cmp.Or(text, href), sep)
				return
			}
			for _, key := range []string{"header", "title", "subtitle", "text", "content", "fields", "body", "elements", "columns", "actions", "alt"} {
				visit(v[key], depth+1, sep)
			}
		}
	}
	visit(card, 0, "\n")
	if out.Len() == 0 {
		return "[interactive]"
	}
	text := out.String()
	if len(text) > cardTextLimit {
		end := cardTextLimit - len("…")
		for !utf8.RuneStart(text[end]) {
			end--
		}
		return text[:end] + "…"
	}
	return text
}
