package smartlist

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/alexgorbatchev/engine-cli/internal/progress"
)

func TestDesktopFixturesRoundTrip(t *testing.T) {
	for _, name := range []string{"desktop-5.1.0", "desktop-5.1.0-addendum"} {
		data, err := os.ReadFile(filepath.Join("..", "fixturecapture", "testdata", name, "cases.json"))
		if err != nil {
			t.Fatal(err)
		}
		var fixture struct {
			Cases []struct{ Name, Rules string }
		}
		if err := json.Unmarshal(data, &fixture); err != nil {
			t.Fatal(err)
		}
		for _, c := range fixture.Cases {
			t.Run(name+"/"+c.Name, func(t *testing.T) {
				doc, saved, err := parse(c.Rules, "America/Los_Angeles")
				if err != nil {
					t.Fatalf("parse: %v; %s", err, c.Rules)
				}
				got, err := updatedRules(c.Rules, doc)
				if err != nil || got != c.Rules {
					t.Fatalf("round trip changed stored bytes: %v\n%s", err, got)
				}
				encoded, err := encode(doc)
				if err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(encoded, saved) {
					t.Fatalf("native encoding differs\ngot %#v\nwant %#v", encoded, saved)
				}
			})
		}
	}
}
func TestDesktopPaddedNumbersStayEditable(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "fixturecapture", "testdata", "desktop-5.1.0-paths", "cases.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Cases []struct{ Name, Rules string }
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	want := map[string]Rule{
		"bpm-equal-padded":  {Filter: "bpm", Condition: "equal", Value: "120"},
		"year-equal-padded": {Filter: "year", Condition: "equal", Value: "199"},
		"bpm-range-padded":  {Filter: "bpm", Condition: "range", Value: "100", Upper: "130"},
	}
	if len(fixture.Cases) != len(want) {
		t.Fatalf("cases=%d, want %d", len(fixture.Cases), len(want))
	}
	for _, c := range fixture.Cases {
		t.Run(c.Name, func(t *testing.T) {
			doc, saved, err := parse(c.Rules, "UTC")
			if err != nil {
				t.Fatal(err)
			}
			rule := doc.Rules[0]
			rule.OriginalIndex = nil
			if rule != want[c.Name] {
				t.Fatalf("rule=%+v, want %+v", rule, want[c.Name])
			}
			if got, err := updatedRules(c.Rules, doc); err != nil || got != c.Rules {
				t.Fatalf("unchanged save rewrote the rules: %v\n%s", err, got)
			}
			doc.Rules = append(doc.Rules, Rule{Filter: "title", Condition: "contains", Value: "x"})
			updated, err := updatedRules(c.Rules, doc)
			if err != nil {
				t.Fatal(err)
			}
			_, after, err := parse(updated, "UTC")
			if err != nil || after.Rules[0] != saved.Rules[0] {
				t.Fatalf("editing another rule changed the padded one: %v\n%s", err, updated)
			}
		})
	}
}

func TestPaddedNumberBounds(t *testing.T) {
	for param, want := range map[string]string{"000": "0", "0009999": "9999", "00010000": "", "0 1": "", "-01": "", "": ""} {
		rule, err := decodeRule(storedRule{Col: "year", Con: "=", Param: param, Version: ruleVersion}, time.UTC)
		if want == "" && err == nil || want != "" && (err != nil || rule.Value != want) {
			t.Errorf("param %q: value=%q err=%v, want %q", param, rule.Value, err, want)
		}
	}
	reversed := storedRule{Col: "year", Con: "BETWEEN", Param: "0200 AND 0100", Version: ruleVersion}
	if _, err := decodeRule(reversed, time.UTC); err == nil {
		t.Error("a reversed range was read as editable")
	}
}
func TestRuleCatalogEncodesEveryCondition(t *testing.T) {
	for _, f := range RuleCatalog().Filters {
		for _, c := range f.Conditions {
			t.Run(f.ID+"/"+c.ID, func(t *testing.T) {
				r := Rule{Filter: f.ID, Condition: c.ID, Value: "12"}
				switch f.Editor {
				case "text":
					r.Value = "' % _ \\ 音楽"
					if f.ID == "file_type" {
						r.Value = ".mp3"
					}
					if c.ID == "empty" {
						r.Value = "false"
					}
				case "date":
					r.Value = "2026-11-01"
				case "boolean":
					r.Value = "true"
				case "rating":
					r.Value = "4"
				case "duration":
					r.Value = "3:05"
				}
				if c.ID == "range" {
					r.Upper = "24"
				}
				loc, err := time.LoadLocation("America/Los_Angeles")
				if err != nil {
					t.Fatal(err)
				}
				saved, err := encodeRule(r, loc)
				if err != nil {
					t.Fatal(err)
				}
				decoded, err := decodeRule(saved, loc)
				if err != nil {
					t.Fatal(err)
				}
				again, err := encodeRule(decoded, loc)
				if err != nil || saved != again {
					t.Fatalf("encoding not stable: %#v, %#v, %v", saved, again, err)
				}
			})
		}
	}
}
func TestInvalidRuleInputs(t *testing.T) {
	cases := []struct {
		rule          Rule
		field, reason string
	}{
		{Rule{Filter: "unknown", Condition: "equal", Value: "x"}, "filter", "unsupported"},
		{Rule{Filter: "title", Condition: "range", Value: "a", Upper: "z"}, "condition", "unsupported"},
		{Rule{Filter: "title", Condition: "equal", Value: "a", Upper: "z"}, "upper", "unsupported"},
		{Rule{Filter: "title", Condition: "empty", Value: "yes"}, "value", "choice"},
		{Rule{Filter: "file_type", Condition: "equal", Value: "mp3%"}, "value", "file_type"},
		{Rule{Filter: "file_type", Condition: "equal", Value: ""}, "value", "required"},
		{Rule{Filter: "bpm", Condition: "equal", Value: ""}, "value", "required"},
		{Rule{Filter: "bpm", Condition: "equal", Value: "-1"}, "value", "whole_number"},
		{Rule{Filter: "bpm", Condition: "equal", Value: "120.5"}, "value", "whole_number"},
		{Rule{Filter: "bpm", Condition: "equal", Value: "0120"}, "value", "whole_number"},
		{Rule{Filter: "bpm", Condition: "equal", Value: "99999999999999999999"}, "value", "too_large"},
		{Rule{Filter: "bpm", Condition: "equal", Value: "9007199254740992"}, "value", "too_large"},
		{Rule{Filter: "year", Condition: "greater", Value: "1e3"}, "value", "whole_number"},
		{Rule{Filter: "year", Condition: "equal", Value: "10000"}, "value", "too_large"},
		{Rule{Filter: "bpm", Condition: "range", Value: "abc", Upper: "100"}, "value", "whole_number"},
		{Rule{Filter: "bpm", Condition: "range", Value: "120", Upper: "100"}, "upper", "range_order"},
		{Rule{Filter: "bpm", Condition: "range", Value: "120", Upper: ""}, "upper", "required"},
		{Rule{Filter: "bpm", Condition: "range", Value: "120", Upper: "1e3"}, "upper", "whole_number"},
		{Rule{Filter: "year", Condition: "range", Value: "1990", Upper: "10000"}, "upper", "too_large"},
		{Rule{Filter: "rating", Condition: "equal", Value: "6"}, "value", "choice"},
		{Rule{Filter: "key", Condition: "compatible", Value: "24"}, "value", "choice"},
		{Rule{Filter: "grid", Condition: "exists", Value: "1"}, "value", "choice"},
		{Rule{Filter: "stems", Condition: "exists", Value: "no"}, "value", "choice"},
		{Rule{Filter: "date_added", Condition: "equal", Value: ""}, "value", "required"},
		{Rule{Filter: "date_added", Condition: "equal", Value: "2026-02-30"}, "value", "date"},
		{Rule{Filter: "date_added", Condition: "before", Value: "1960-01-01"}, "value", "date"},
		{Rule{Filter: "length", Condition: "equal", Value: ""}, "value", "required"},
		{Rule{Filter: "length", Condition: "equal", Value: "abc"}, "value", "duration"},
		{Rule{Filter: "length", Condition: "equal", Value: "3:60"}, "value", "duration"},
		{Rule{Filter: "length", Condition: "equal", Value: "3:5"}, "value", "duration"},
		{Rule{Filter: "length", Condition: "equal", Value: "3:+5"}, "value", "duration"},
		{Rule{Filter: "length", Condition: "equal", Value: "1:2:3"}, "value", "duration"},
		{Rule{Filter: "length", Condition: "equal", Value: "-1:30"}, "value", "duration"},
		{Rule{Filter: "length", Condition: "equal", Value: "9007199254740992"}, "value", "too_large"},
		{Rule{Filter: "length", Condition: "equal", Value: "150119987579017:00"}, "value", "too_large"},
	}
	for _, test := range cases {
		r := test.rule
		t.Run(r.Filter+"/"+r.Condition+"/"+r.Value+"/"+r.Upper, func(t *testing.T) {
			_, err := encodeRule(r, time.UTC)
			var refused *RuleError
			if !errors.As(err, &refused) || refused.Field != test.field || refused.Reason != test.reason {
				t.Fatalf("got %v, want %s %s", err, test.field, test.reason)
			}
		})
	}
	for _, doc := range []Document{{Match: "all"}, {Match: "invalid", Rules: []Rule{{Filter: "title", Condition: "equal"}}}, {Match: "all", TimeZone: "invalid/zone", Rules: []Rule{{Filter: "title", Condition: "equal"}}}, {Match: "all", Rules: make([]Rule, 9)}} {
		_, err := encode(doc)
		if progress.ErrorCode(err) != "smartlist_rules_invalid" || InvalidRule(err) != nil {
			t.Fatalf("document %#v: %v", doc, err)
		}
	}
}

// A refusal names the rule by its position in the request, so a client can
// point at the field that caused it.
func TestRefusedRuleIsNamed(t *testing.T) {
	doc := Document{Match: "all", Rules: []Rule{
		{Filter: "genre", Condition: "equal", Value: "House"},
		{Filter: "bpm", Condition: "range", Value: "124", Upper: "126"},
		{Filter: "year", Condition: "greater", Value: "1e3"},
	}}
	_, err := encode(doc)
	if progress.ErrorCode(err) != "smartlist_rules_invalid" {
		t.Fatalf("code %q", progress.ErrorCode(err))
	}
	if got := InvalidRule(err); got == nil || *got != (RuleError{Index: 2, Field: "value", Reason: "whole_number"}) {
		t.Fatalf("refusal %#v", got)
	}
	if err.Error() != "rule 3 value: must be a whole number of 0 or more" {
		t.Fatalf("message %q", err.Error())
	}
}

// Desktop compiles a blank text value to a match on every track that has the
// field, so Engine keeps saving it; leaving it out is the editor's choice.
func TestBlankTextValueStaysSavable(t *testing.T) {
	saved, err := encodeRule(Rule{Filter: "title", Condition: "contains", Value: ""}, time.UTC)
	if err != nil || saved.Param != "'%%'" {
		t.Fatalf("%#v %v", saved, err)
	}
}

func TestCatalogStatesValueLimits(t *testing.T) {
	for _, f := range RuleCatalog().Filters {
		want := map[string]int64{"bpm": maxNumber, "year": 9999, "length": maxNumber}[f.ID]
		if f.Max != want {
			t.Errorf("%s max %d, want %d", f.ID, f.Max, want)
		}
		pattern := ""
		if f.ID == "file_type" {
			pattern = fileTypePattern.String()
		}
		if f.Pattern != pattern {
			t.Errorf("%s pattern %q", f.ID, f.Pattern)
		}
	}
}
func TestUnsupportedDocumentsStayReadOnly(t *testing.T) {
	for _, raw := range []string{`oops`, `null`, `{"match":"all","rules":[],"rv":2}`, `{"match":"all","rules":[{"col":"title","con":"=","param":"'x'","v":"9.0.0"}],"rv":2}`, `{"match":"all","rules":[{"col":"title","con":"=","param":"'x'","v":"2.20.0"}],"rv":99}`, `{"match":"all","rules":[{"col":"unknown","con":"=","param":"'x'","v":"2.20.0"}],"rv":2}`, `{"match":"all","rules":[{"col":"title","con":"DROP","param":"'x'","v":"2.20.0"}],"rv":2}`, `{"match":"all","rules":[{"col":"title","con":"=","param":"'x'","v":"2.20.0","unknown":1}],"rv":2}`} {
		if _, _, err := parse(raw, "UTC"); err == nil {
			t.Fatalf("accepted %s", raw)
		}
		if _, err := updatedRules(raw, Document{}); err == nil {
			t.Fatalf("edited %s", raw)
		}
	}
}
func TestChangedRulePreservesUntouchedNativeData(t *testing.T) {
	raw := ` {"rv":1,"rules":[{"col":"dateAdded","con":"BETWEEN","param":"1793343600 AND 1793429999","v":"2.21.0"},{"col":"title","con":"LIKE","param":"'%house%'","v":"2.20.0"}],"match":"all"} `
	doc, before, err := parse(raw, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	doc.Rules[1].Value = "techno"
	next, err := updatedRules(raw, doc)
	if err != nil {
		t.Fatal(err)
	}
	_, after, err := parse(next, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	if before.Rules[0] != after.Rules[0] || after.Rules[1].Param != "'%techno%'" {
		t.Fatalf("unexpected rows: %#v", after)
	}
	doc.Match = "invalid"
	if _, err := updatedRules(raw, doc); err == nil {
		t.Fatal("invalid update accepted")
	}
}

func TestRemovingEarlierRulePreservesNativeDateBoundary(t *testing.T) {
	raw := `{"rv":2,"match":"all","rules":[{"col":"title","con":"LIKE","param":"'%house%'","v":"2.20.0"},{"col":"dateAdded","con":"BETWEEN","param":"1793343600 AND 1793429999","v":"2.21.0"}]}`
	doc, before, err := parse(raw, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	doc.Rules = doc.Rules[1:]
	next, err := updatedRules(raw, doc)
	if err != nil {
		t.Fatal(err)
	}
	_, after, err := parse(next, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	if after.Rules[0] != before.Rules[1] {
		t.Fatalf("removing neighbor changed date: %#v != %#v", after.Rules[0], before.Rules[1])
	}
}

func TestIdenticalDisplayedDatesRetainTheirOwnSource(t *testing.T) {
	raw := `{"rv":2,"match":"all","rules":[{"col":"dateAdded","con":"BETWEEN","param":"1793318400 AND 1793404799","v":"2.20.0"},{"col":"dateAdded","con":"BETWEEN","param":"1793343600 AND 1793429999","v":"2.21.0"}]}`
	doc, before, err := parse(raw, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	if doc.Rules[0].Value != doc.Rules[1].Value {
		t.Fatal("fixture dates differ")
	}
	doc.Rules = doc.Rules[1:]
	next, err := updatedRules(raw, doc)
	if err != nil {
		t.Fatal(err)
	}
	_, after, err := parse(next, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	if after.Rules[0] != before.Rules[1] {
		t.Fatal("selected wrong source date")
	}
	for _, index := range []int{-1, 2} {
		doc.Rules[0].OriginalIndex = new(index)
		_, err := updatedRules(raw, doc)
		if got := InvalidRule(err); got == nil || *got != (RuleError{Index: 0, Field: "original_index", Reason: "unsupported"}) {
			t.Fatalf("invalid source index: %v", err)
		}
	}
	doc.Rules[0].OriginalIndex = new(1)
	doc.Rules = append(doc.Rules, doc.Rules[0])
	_, err = updatedRules(raw, doc)
	if got := InvalidRule(err); got == nil || *got != (RuleError{Index: 1, Field: "original_index", Reason: "unsupported"}) {
		t.Fatalf("duplicate source index: %v", err)
	}
}

// Desktop saves these rules itself, so a value that does not follow its native
// format means the row is damaged. Reading it any other way would show, and
// match, a rule Desktop never saved.
func TestDamagedSavedRulesAreRefused(t *testing.T) {
	for _, saved := range []storedRule{
		{Col: "title", Con: "=", Param: "Night"},
		{Col: "title", Con: "=", Param: `'Night\'`},
		{Col: "title", Con: "=", Param: `'Night\n'`},
		{Col: "dateAdded", Con: "BETWEEN", Param: "1767225600"},
		{Col: "dateAdded", Con: "<", Param: "1767225600 AND 1767312000"},
		{Col: "dateAdded", Con: ">", Param: "1767225600 AND 1767312000"},
		{Col: "dateAdded", Con: "LIKE", Param: "1767225600"},
		{Col: "dateAdded", Con: "<", Param: "yesterday"},
	} {
		t.Run(saved.Col+" "+saved.Con+" "+saved.Param, func(t *testing.T) {
			if rule, err := decodeRule(saved, time.UTC); err == nil {
				t.Fatalf("decodeRule(%#v) = %#v, want the damaged rule refused", saved, rule)
			}
		})
	}
}
