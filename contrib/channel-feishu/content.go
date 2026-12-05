package main

import (
	"encoding/json"
	"maps"
	"regexp"
	"slices"
	"strings"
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

var addressedUserToken = regexp.MustCompile(`@_user_[0-9]+(?:$|[^A-Za-z0-9_])`)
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
func contentMentions(kind, content string) (mentioned, broadcast bool) {
	if kind != "text" && kind != "post" {
		return false, false
	}
	var v messageBody
	if json.Unmarshal([]byte(content), &v) != nil {
		return false, false
	}
	if kind == "text" {
		return addressedUserToken.MatchString(v.Text), mentionAllToken.MatchString(v.Text)
	}
	if v.Content != nil {
		return v.atMentions()
	}
	// Display chooses one locale, but a recipient may see another rendition.
	var locales map[string]messageBody
	if json.Unmarshal([]byte(content), &locales) == nil {
		for _, post := range locales {
			at, all := post.atMentions()
			if all {
				return true, true
			}
			mentioned = mentioned || at
		}
	}
	return mentioned, false
}

func (v messageBody) atMentions() (mentioned, broadcast bool) {
	for _, row := range v.Content {
		for _, n := range row {
			if n.Tag == "at" {
				mentioned = true
				if n.UserID == "all" || n.UserID == "@_all" {
					return true, true
				}
			}
			if n.Tag == "text" && mentionAllToken.MatchString(n.Text) {
				return true, true
			}
		}
	}
	return mentioned, false
}

func messageContent(kind, content string, names mentionNames) (string, []resource) {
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
