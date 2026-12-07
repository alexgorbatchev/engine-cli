package smartlist

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var operators = map[string]string{"contains": "LIKE", "not_contains": "NOT LIKE", "equal": "=", "not_equal": "!=", "begins": "BEGINSWITH", "ends": "ENDSWITH", "empty": "IS", "greater": ">", "less": "<", "range": "BETWEEN", "before": "<", "after": ">", "exists": "=", "compatible": "IN"}
var fileTypePattern = regexp.MustCompile(`^\.?[A-Za-z0-9]+$`)
var digits = regexp.MustCompile(`^[0-9]+$`)
var textEscape = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

// integer accepts a whole number written without signs, exponents or leading
// zeros, which Desktop binds as one integer, up to maximum.
func integer(field, value string, maximum int64) (int64, error) {
	if value == "" {
		return 0, refuse(field, "required")
	}
	if !digits.MatchString(value) || len(value) > 1 && value[0] == '0' {
		return 0, refuse(field, "whole_number")
	}
	n, err := strconv.ParseInt(value, 10, 64)
	if errors.Is(err, strconv.ErrRange) || n > maximum {
		return 0, refuse(field, "too_large")
	}
	return n, err
}

// choice accepts one of a listed control's integer values.
func choice(value string, maximum int64) (int64, error) {
	n, err := integer("value", value, maximum)
	if err != nil {
		return 0, refuse("value", "choice")
	}
	return n, nil
}

const maxNumber int64 = 9007199254740991

func encodeRule(r Rule, loc *time.Location) (storedRule, error) {
	f, ok := findFilter(r.Filter)
	if !ok {
		return storedRule{}, refuse("filter", "unsupported")
	}
	if !supports(f, r.Condition) {
		return storedRule{}, refuse("condition", "unsupported")
	}
	if r.Condition != "range" && r.Upper != "" {
		return storedRule{}, refuse("upper", "unsupported")
	}
	saved := storedRule{Col: f.column, Con: operators[r.Condition], Version: ruleVersion}
	var err error
	switch {
	case f.Editor == "text":
		saved.Param, err = encodeText(r, &saved.Con)
	case f.Editor == "date":
		saved.Param, err = encodeDate(r, loc, &saved.Con)
	case f.Editor == "boolean":
		if r.Value != "true" && r.Value != "false" {
			err = refuse("value", "choice")
		} else {
			saved.Param = r.Value
		}
	case f.Editor == "key":
		var key int64
		key, err = choice(r.Value, 23)
		if r.Condition == "compatible" {
			relative := key + 1
			if key%2 != 0 {
				relative = key - 1
			}
			saved.Param = fmt.Sprintf("(%d,%d,%d,%d)", key, relative, (key+22)%24, (key+2)%24)
		} else {
			saved.Param = r.Value
		}
	case f.Editor == "rating":
		var rating int64
		rating, err = choice(r.Value, 5)
		saved.Param = strconv.FormatInt(rating*20, 10)
	case f.Editor == "duration":
		saved.Param, err = encodeDuration(r.Value, f.Max)
	default:
		saved.Param, err = encodeNumber(r, f.Max)
	}
	if err != nil {
		return storedRule{}, err
	}
	return saved, nil
}
func encodeNumber(r Rule, maximum int64) (string, error) {
	lower, err := integer("value", r.Value, maximum)
	if err != nil || r.Condition != "range" {
		return r.Value, err
	}
	upper, err := integer("upper", r.Upper, maximum)
	if err != nil {
		return "", err
	}
	if upper < lower {
		return "", refuse("upper", "range_order")
	}
	return r.Value + " AND " + r.Upper, nil
}
func encodeText(r Rule, con *string) (string, error) {
	value := textEscape.Replace(r.Value)
	if r.Filter == "file_type" {
		if r.Value == "" {
			return "", refuse("value", "required")
		}
		if !fileTypePattern.MatchString(r.Value) {
			return "", refuse("value", "file_type")
		}
		*con = "LIKE"
		value = strings.TrimPrefix(value, ".")
	} else {
		switch r.Condition {
		case "contains", "not_contains":
			value = "%" + value + "%"
		case "begins":
			value += "%"
		case "ends":
			value = "%" + value
		case "empty":
			if r.Value != "true" && r.Value != "false" {
				return "", refuse("value", "choice")
			}
			if r.Value == "false" {
				*con = "IS NOT"
			}
		}
	}
	return "'" + value + "'", nil
}
func encodeDate(r Rule, loc *time.Location, con *string) (string, error) {
	if r.Value == "" {
		return "", refuse("value", "required")
	}
	// Desktop finds numbers in a saved date as unsigned digits, so a day
	// before the epoch would read back as another day.
	day, err := time.ParseInLocation("2006-01-02", r.Value, loc)
	if err != nil || day.Unix() < 0 {
		return "", refuse("value", "date")
	}
	start, end := day.Unix(), day.AddDate(0, 0, 1).Unix()-1
	switch r.Condition {
	case "equal":
		*con = "BETWEEN"
		return fmt.Sprintf("%d AND %d", start, end), nil
	case "before":
		return strconv.FormatInt(start, 10), nil
	default:
		return strconv.FormatInt(end, 10), nil
	}
}

// encodeDuration accepts seconds or minutes:seconds, storing seconds.
func encodeDuration(value string, maximum int64) (string, error) {
	if value == "" {
		return "", refuse("value", "required")
	}
	minutesText, secondsText, isClock := strings.Cut(value, ":")
	if !isClock {
		_, err := integer("value", value, maximum)
		return value, durationRefusal(err)
	}
	if strings.Contains(secondsText, ":") || !digits.MatchString(secondsText) || len(secondsText) != 2 {
		return "", refuse("value", "duration")
	}
	minutes, err := integer("value", minutesText, maximum/60)
	if err != nil {
		return "", durationRefusal(err)
	}
	seconds, _ := strconv.ParseInt(secondsText, 10, 64)
	if seconds > 59 {
		return "", refuse("value", "duration")
	}
	total := minutes*60 + seconds
	if total > maximum {
		return "", refuse("value", "too_large")
	}
	return strconv.FormatInt(total, 10), nil
}

// durationRefusal keeps a length too large to store and calls every other
// malformed length a duration problem.
func durationRefusal(err error) error {
	if err == nil || InvalidRule(err).Reason == "too_large" {
		return err
	}
	return refuse("value", "duration")
}
