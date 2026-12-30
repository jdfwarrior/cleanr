package main

import (
	_ "embed"
	"errors"
	"os"
	"slices"
	"strings"
	"unicode"
)

//go:embed words.txt
var defaults string

// Times are milliseconds on the movie timeline.
type span struct{ start, end int64 }
type word struct {
	span
	text string
}

type lexicon map[string][][]string

func tokens(s string) []string {
	s = strings.Map(func(r rune) rune {
		if r == '\'' || r == '’' {
			return '\''
		}
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			return unicode.ToLower(r)
		}
		return ' '
	}, s)
	var result []string
	for _, part := range strings.Fields(s) {
		part = strings.Trim(part, "'")
		// Dropping this apostrophe would turn an ordinary contraction into "hell".
		if part != "he'll" {
			part = strings.ReplaceAll(part, "'", "")
		}
		if part != "" {
			result = append(result, part)
		}
	}
	return result
}

func loadWords(path string) (lexicon, error) {
	contents := defaults
	if path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		contents = string(data)
	}
	list := lexicon{}
	for _, line := range strings.Split(contents, "\n") {
		line, _, _ = strings.Cut(line, "#")
		if p := tokens(line); len(p) > 0 {
			list[p[0]] = append(list[p[0]], p)
		}
	}
	if len(list) == 0 {
		return nil, errors.New("empty word list")
	}
	return list, nil
}

func (list lexicon) matches(words []word, pad int64) []span {
	var parts []word
	for _, w := range words {
		for _, t := range tokens(w.text) {
			parts = append(parts, word{w.span, t})
		}
	}
	var out []span
	for i, w := range parts {
	phrases:
		for _, phrase := range list[w.text] {
			if i+len(phrase) > len(parts) {
				continue
			}
			for j := 1; j < len(phrase); j++ {
				if parts[i+j].text != phrase[j] || parts[i+j].start-parts[i+j-1].end > 1000 {
					continue phrases
				}
			}
			out = append(out, span{max(0, w.start-pad), parts[i+len(phrase)-1].end + pad})
		}
	}
	return merge(out)
}

func merge(spans []span) []span {
	slices.SortFunc(spans, func(a, b span) int { return int(a.start - b.start) })
	result := spans[:0]
	for _, s := range spans {
		if n := len(result); n > 0 && s.start <= result[n-1].end {
			result[n-1].end = max(result[n-1].end, s.end)
		} else {
			result = append(result, s)
		}
	}
	return result
}
