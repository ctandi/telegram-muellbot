// Package i18n holds the bot's texts in German and English.
//
// The texts live in de.toml and en.toml and are compiled into the binary.
// Keys are flat names like "welcome_text" (no nested tables), and values may
// contain {placeholders}.
package i18n

import (
	"embed"
	"fmt"
	"strings"

	"github.com/BurntSushi/toml"
)

//go:embed de.toml en.toml
var files embed.FS

// Languages the bot speaks. The first one is the fallback.
var Languages = []string{"de", "en"}

var catalogs = map[string]map[string]string{}

func init() {
	for _, lang := range Languages {
		data, err := files.ReadFile(lang + ".toml")
		if err != nil {
			panic(fmt.Sprintf("i18n: cannot read %s.toml: %v", lang, err))
		}
		m := map[string]string{}
		if err := toml.Unmarshal(data, &m); err != nil {
			// A broken text file is a programming error, so fail loudly at startup.
			panic(fmt.Sprintf("i18n: %s.toml is not valid (only flat key = \"text\" lines are allowed): %v", lang, err))
		}
		catalogs[lang] = m
	}
}

// Valid reports whether lang is a language the bot speaks.
func Valid(lang string) bool {
	_, ok := catalogs[lang]
	return ok
}

// T returns the text for key in the given language. Placeholders are filled
// from the name/value pairs: T("de", "hello", "name", "Anna") replaces
// {name} with "Anna".
//
// If the key is missing in the language, the German text is used, and if that
// is missing too, the key itself. A visible key in the chat is ugly but
// harmless, and much better than an empty message.
func T(lang, key string, pairs ...string) string {
	text, ok := catalogs[lang][key]
	if !ok {
		text, ok = catalogs[Languages[0]][key]
	}
	if !ok {
		return key
	}
	if len(pairs)%2 != 0 {
		// Odd number of arguments: a bug in the calling code. Don't guess.
		return text
	}
	for i := 0; i < len(pairs); i += 2 {
		text = strings.ReplaceAll(text, "{"+pairs[i]+"}", pairs[i+1])
	}
	return text
}

// Keys returns all keys of a language. Used by the test that makes sure both
// languages have the same keys.
func Keys(lang string) []string {
	keys := make([]string, 0, len(catalogs[lang]))
	for k := range catalogs[lang] {
		keys = append(keys, k)
	}
	return keys
}

// Placeholders returns the {names} used in a text, for the consistency test.
func Placeholders(lang, key string) []string {
	text := catalogs[lang][key]
	var out []string
	for {
		start := strings.IndexByte(text, '{')
		if start < 0 {
			return out
		}
		end := strings.IndexByte(text[start:], '}')
		if end < 0 {
			return out
		}
		out = append(out, text[start+1:start+end])
		text = text[start+end+1:]
	}
}
