package main

import (
	_ "embed"
	"encoding/json"
	"strings"
)

//go:embed data/emoji.json
var stdEmojiJSON []byte

// Standard emoji, using the same shortcodes Slack does (iamcal/emoji-data).
type stdEmoji struct {
	chars map[string]string   // shortcode -> unicode
	skin  map[string][]string // shortcode -> [tone2..tone6]
	order []string            // shortcodes in display order (aliases included)
}

func loadStdEmoji() *stdEmoji {
	var raw struct {
		E map[string]string   `json:"e"`
		O []string            `json:"o"`
		S map[string][]string `json:"s"`
	}
	if err := json.Unmarshal(stdEmojiJSON, &raw); err != nil {
		panic("bad embedded emoji.json: " + err.Error())
	}
	return &stdEmoji{chars: raw.E, skin: raw.S, order: raw.O}
}

// get returns the unicode for a shortcode, optionally with a skin tone (2..6).
func (s *stdEmoji) get(name string, tone int) (string, bool) {
	c, ok := s.chars[name]
	if !ok {
		return "", false
	}
	if tone >= 2 && tone <= 6 {
		if v, ok := s.skin[name]; ok && len(v) == 5 {
			return v[tone-2], true
		}
	}
	return c, true
}

// skin-tone pseudo emoji (":skin-tone-3:") are valid names in Slack.
func isSkinTone(name string) bool {
	return len(name) == 11 && strings.HasPrefix(name, "skin-tone-") && name[10] >= '2' && name[10] <= '6'
}
