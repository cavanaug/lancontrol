package switches

import "regexp"

type LAGMemberDescription struct {
	Port        string `json:"port"`
	Description string `json:"description"`
}

// LogicalDescription records the staged baseline. Members is populated only
// when the switch stores the logical description in its physical ports.
type LogicalDescription struct {
	Port        string                 `json:"port"`
	Description string                 `json:"description,omitempty"`
	Members     []LAGMemberDescription `json:"member_descriptions,omitempty"`
}

const lagDescriptionTag = "lag.desc-"

var lagDescriptionSuffix = regexp.MustCompile(`(^|[ \t])lag\.desc-`)

// SplitLAGMemberDescription treats the first standalone marker as the start of
// a trailing field. Its value runs to the end of the description verbatim.
func SplitLAGMemberDescription(raw string) (label, value string) {
	if marker := lagDescriptionSuffix.FindStringIndex(raw); marker != nil {
		return raw[:marker[0]], raw[marker[1]:]
	}
	return raw, ""
}

func WithLAGMemberDescription(raw, value string) string {
	if marker := lagDescriptionSuffix.FindStringIndex(raw); marker != nil {
		if value == "" {
			return raw[:marker[0]]
		}
		return raw[:marker[1]] + value
	}
	if value == "" {
		return raw
	}
	if raw == "" {
		return lagDescriptionTag + value
	}
	return raw + " " + lagDescriptionTag + value
}
