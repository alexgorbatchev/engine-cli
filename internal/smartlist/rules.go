package smartlist

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/alexgorbatchev/engine-cli/internal/progress"
)

const ruleVersion = "2.20.0"

type Rule struct {
	OriginalIndex *int   `json:"original_index,omitempty"`
	Filter        string `json:"filter"`
	Condition     string `json:"condition"`
	Value         string `json:"value"`
	Upper         string `json:"upper,omitempty"`
}
type Document struct {
	Match    string `json:"match"`
	Rules    []Rule `json:"rules"`
	TimeZone string `json:"time_zone"`
}
type storedRule struct {
	Col     string `json:"col"`
	Con     string `json:"con"`
	Param   string `json:"param"`
	Version string `json:"v"`
}
type storedDocument struct {
	Match   string       `json:"match"`
	Rules   []storedRule `json:"rules"`
	Version int          `json:"rv"`
}

func invalid() error {
	return &progress.Error{Code: "smartlist_rules_invalid", Cause: fmt.Errorf("invalid Smartlist rules")}
}

// RuleError names the rule a document was refused for: its zero-based position
// in the request, the field at fault (filter, condition, value, upper or
// original_index) and a stable reason clients map to their own message.
type RuleError struct {
	Index  int    `json:"index"`
	Field  string `json:"field"`
	Reason string `json:"reason"`
}

var ruleReasons = map[string]string{
	"required":     "is required",
	"whole_number": "must be a whole number of 0 or more",
	"too_large":    "is larger than the field allows",
	"range_order":  "must not be below the lower value",
	"duration":     "must be seconds or minutes:seconds",
	"date":         "must be a date from 1970 onward",
	"file_type":    "must be letters and digits, optionally after a dot",
	"choice":       "is not one of the listed values",
	"unsupported":  "is not supported here",
}

func (e *RuleError) Error() string {
	return fmt.Sprintf("rule %d %s: %s", e.Index+1, e.Field, ruleReasons[e.Reason])
}

func refuse(field, reason string) error { return &RuleError{Field: field, Reason: reason} }

// ruleRefusal places a rule's refusal at its index under the document code.
func ruleRefusal(index int, err error) error {
	var refused *RuleError
	if !errors.As(err, &refused) {
		return err
	}
	refused.Index = index
	return &progress.Error{Code: "smartlist_rules_invalid", Cause: refused}
}

// InvalidRule returns the rule a write was refused for, or nil when the
// refusal concerns the whole document or another failure.
func InvalidRule(err error) *RuleError {
	var refused *RuleError
	if errors.As(err, &refused) {
		return refused
	}
	return nil
}
func location(zone string) (*time.Location, error) {
	if zone == "" {
		zone = "UTC"
	}
	loc, err := time.LoadLocation(zone)
	if err != nil {
		return nil, invalid()
	}
	return loc, nil
}
func encode(doc Document) (storedDocument, error) {
	return encodeWithOriginals(doc, nil)
}

func encodeWithOriginals(doc Document, originals map[int]storedRule) (storedDocument, error) {
	loc, err := location(doc.TimeZone)
	if err != nil {
		return storedDocument{}, err
	}
	if doc.Match != "all" && doc.Match != "one" || len(doc.Rules) < 1 || len(doc.Rules) > 8 {
		return storedDocument{}, invalid()
	}
	saved := storedDocument{Match: doc.Match, Version: 2}
	for index, r := range doc.Rules {
		if original, ok := originals[index]; ok {
			saved.Rules = append(saved.Rules, original)
			continue
		}
		next, err := encodeRule(r, loc)
		if err != nil {
			return storedDocument{}, ruleRefusal(index, err)
		}
		saved.Rules = append(saved.Rules, next)
	}
	return saved, nil
}
func parse(raw string, zone string) (Document, storedDocument, error) {
	loc, err := location(zone)
	if err != nil {
		return Document{}, storedDocument{}, err
	}
	var stored storedDocument
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&stored); err != nil || !json.Valid([]byte(raw)) || (stored.Version != 1 && stored.Version != 2) || len(stored.Rules) < 1 || len(stored.Rules) > 8 || (stored.Match != "all" && stored.Match != "one") {
		return Document{}, storedDocument{}, invalid()
	}
	doc := Document{Match: stored.Match, TimeZone: loc.String()}
	for index, s := range stored.Rules {
		if readable, _ := checkRuleVersion(s.Version); !readable {
			return Document{}, storedDocument{}, invalid()
		}
		r, err := decodeRule(s, loc)
		if err != nil {
			return Document{}, storedDocument{}, err
		}
		r.OriginalIndex = new(index)
		doc.Rules = append(doc.Rules, r)
	}
	return doc, stored, nil
}

// describeReadOnly decodes recognizable rules for display while the strict parser
// remains the sole authority on whether the whole document can be edited.
func describeReadOnly(raw string, loc *time.Location) (doc Document, count *int, reason string) {
	doc = Document{Rules: []Rule{}, TimeZone: loc.String()}
	reason = "smartlist_rules_unreadable"
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &fields); err != nil {
		return doc, nil, reason
	}
	var version int
	if err := json.Unmarshal(fields["rv"], &version); err == nil && version > 2 {
		reason = "smartlist_rules_newer_format"
	}
	var match string
	if err := json.Unmarshal(fields["match"], &match); err == nil && (match == "all" || match == "one") {
		doc.Match = match
	}
	var saved []json.RawMessage
	if err := json.Unmarshal(fields["rules"], &saved); err != nil || saved == nil {
		return doc, nil, reason
	}
	for index, rawRule := range saved {
		var entry storedRule
		reader := json.NewDecoder(strings.NewReader(string(rawRule)))
		reader.DisallowUnknownFields()
		if err := reader.Decode(&entry); err != nil {
			continue
		}
		readable, newer := checkRuleVersion(entry.Version)
		if newer {
			reason = "smartlist_rules_newer_format"
		}
		if !readable {
			continue
		}
		rule, err := decodeRule(entry, loc)
		if err == nil {
			rule.OriginalIndex = new(index)
			doc.Rules = append(doc.Rules, rule)
		}
	}
	return doc, new(len(saved)), reason
}

func checkRuleVersion(value string) (readable bool, newer bool) {
	parts := strings.Split(value, ".")
	if len(parts) != 3 {
		return false, false
	}
	var nums [3]int
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 || n > 1023 {
			return false, false
		}
		nums[i] = n
	}
	readable = nums[0] < 2 || nums[0] == 2 && (nums[1] < 21 || nums[1] == 21 && nums[2] == 0)
	return readable, !readable
}
func revision(title, raw string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(title+"\x00"+raw)))
}

// Unchanged saves preserve the exact original document, including whitespace,
// rule versions and native date boundaries. Changed rows alone are re-encoded.
func updatedRules(raw string, doc Document) (string, error) {
	before, stored, err := parse(raw, doc.TimeZone)
	if err != nil {
		return "", &progress.Error{Code: "smartlist_rules_read_only", Cause: err}
	}
	if reflect.DeepEqual(before.Rules, doc.Rules) && before.Match == doc.Match {
		return raw, nil
	}
	seen := make(map[int]bool)
	originals := make(map[int]storedRule)
	for i, r := range doc.Rules {
		if r.OriginalIndex == nil {
			continue
		}
		index := *r.OriginalIndex
		if index < 0 || index >= len(before.Rules) || seen[index] {
			return "", ruleRefusal(i, refuse("original_index", "unsupported"))
		}
		seen[index] = true
		if reflect.DeepEqual(r, before.Rules[index]) {
			originals[i] = stored.Rules[index]
		}
	}
	next, err := encodeWithOriginals(doc, originals)
	if err != nil {
		return "", err
	}
	data, err := json.Marshal(next)
	return string(data), err
}
func supports(f Filter, condition string) bool {
	return slices.ContainsFunc(f.Conditions, func(c Condition) bool { return c.ID == condition })
}
