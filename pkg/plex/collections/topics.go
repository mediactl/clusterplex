package collections

import (
	"strings"
	"unicode"
)

// topicLabelPrefix starts every topic label; Plex keeps a label's first
// letter a capital, so it is written with one. It is clustarr's
// topics.LabelPrefix.
const topicLabelPrefix = "Clustarr-topic-"

// TopicLabel is the Plex label a collection about topic carries: the
// prefix and the topic's slug (lower case, only its letters and digits),
// or "" when the slug is empty. It is clustarr's topics.Label byte for
// byte: clustarr's users controller excludes the same string.
func TopicLabel(topic string) string {
	slug := strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return r
		}
		return -1
	}, strings.ToLower(topic))
	if slug == "" {
		return ""
	}
	return topicLabelPrefix + slug
}

// wantedLabels are the labels the collection carries: the spec's own, then a
// topic label for each topic, without a repeat (in any case, as Plex
// compares labels) and without an empty one.
func wantedLabels(spec Spec) []string {
	var out []string
	add := func(l string) {
		if l == "" {
			return
		}
		for _, o := range out {
			if strings.EqualFold(o, l) {
				return
			}
		}
		out = append(out, l)
	}
	for _, l := range spec.Labels {
		add(l)
	}
	for _, t := range spec.Topics {
		add(TopicLabel(t))
	}
	return out
}
