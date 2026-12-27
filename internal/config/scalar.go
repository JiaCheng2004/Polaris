package config

import (
	"fmt"
	"math"
	"reflect"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// setScalar stores a single value in a field according to the type of the
// field. Text fields keep what was written, so an account number such as
// 012345678901 is not changed by being read as a number first.
func setScalar(target reflect.Value, value *node) error {
	if target.Type() == reflect.TypeFor[time.Duration]() {
		duration, err := parseDuration(value)
		if err != nil {
			return err
		}
		target.SetInt(int64(duration))
		return nil
	}
	switch target.Kind() {
	case reflect.String:
		target.SetString(value.text)
	case reflect.Bool:
		parsed, err := parseBool(value)
		if err != nil {
			return err
		}
		target.SetBool(parsed)
	case reflect.Int, reflect.Int64:
		number, err := parseInteger(value)
		if err != nil {
			return err
		}
		if target.OverflowInt(number) {
			return value.wrongType(wantInteger)
		}
		target.SetInt(number)
	case reflect.Float64:
		number, err := parseFloat(value)
		if err != nil {
			return err
		}
		target.SetFloat(number)
	default:
		return fmt.Errorf("cannot be read into the type %s", target.Type())
	}
	return nil
}

// wrongType explains what a setting needs and shows what the file says. It does
// not show the value of a variable, which may be a secret.
func (n *node) wrongType(want string) error {
	switch {
	case n.tag == "":
		return fmt.Errorf("must be %s", want)
	case n.text != n.written:
		return fmt.Errorf("must be %s; the text from %s cannot be used", want, n.written)
	case n.tag == "!!str":
		return fmt.Errorf("must be %s, not the text %q", want, n.written)
	default:
		return fmt.Errorf("must be %s, not %s", want, n.written)
	}
}

func parseDuration(value *node) (time.Duration, error) {
	if value.tag == "!!str" || value.tag == "" {
		if duration, err := time.ParseDuration(value.text); err == nil {
			return duration, nil
		}
	}
	return 0, value.wrongType("a duration with a unit, such as 30s or 5m")
}

// parseBool accepts the YAML 1.1 words next to true and false, also as text,
// because a ${NAME} reference always gives text.
func parseBool(value *node) (bool, error) {
	text := strings.ToLower(value.text)
	switch {
	case value.tag == "!!int" || value.tag == "!!float":
	case text == "y" || text == "yes" || text == "on":
		return true, nil
	case text == "n" || text == "no" || text == "off":
		return false, nil
	default:
		if parsed, err := strconv.ParseBool(text); err == nil {
			return parsed, nil
		}
	}
	return false, value.wrongType("true or false")
}

const wantInteger = "a whole number of at most 64 bits"

func parseInteger(value *node) (int64, error) {
	var number int64
	var err error
	switch value.tag {
	case "":
		number, err = strconv.ParseInt(value.text, 10, 64)
	case "!!int":
		err = value.asYAML(&number)
	case "!!float":
		// YAML reads 1e6 and 8080.0 as floating point, yet both are whole.
		var float float64
		float, err = parseFloat(value)
		number = int64(float)
		if math.Abs(float) >= 1<<63 || float64(number) != float {
			err = strconv.ErrRange
		}
	default:
		err = strconv.ErrSyntax
	}
	if err != nil {
		return 0, value.wrongType(wantInteger)
	}
	return number, nil
}

// parseFloat rejects the special values that YAML and Go can express but no
// setting can use. Every comparison with NaN is false, so a NaN would pass range
// checks unnoticed, and it cannot be encoded as JSON.
func parseFloat(value *node) (float64, error) {
	var number float64
	var err error
	switch value.tag {
	case "":
		number, err = strconv.ParseFloat(value.text, 64)
	case "!!int", "!!float":
		err = value.asYAML(&number)
	default:
		err = strconv.ErrSyntax
	}
	if err != nil || math.IsNaN(number) || math.IsInf(number, 0) {
		return 0, value.wrongType("a finite number")
	}
	return number, nil
}

// asYAML reads a number with the YAML rules for signs, bases, and separators.
func (n *node) asYAML(target any) error {
	scalar := yaml.Node{Kind: yaml.ScalarNode, Tag: n.tag, Value: n.text}
	return scalar.Decode(target)
}

// ParseRateLimit reads a rate limit such as "60/min": a positive number of
// requests and the window it applies to, which is second, minute, hour, or day.
// The short forms s, sec, m, min, h, and d are accepted, in any case.
func ParseRateLimit(raw string) (limit int64, window time.Duration, err error) {
	count, unit, ok := strings.Cut(strings.TrimSpace(raw), "/")
	if !ok {
		return 0, 0, fmt.Errorf("rate limit %q must have the form count/window, such as 60/min", raw)
	}
	limit, err = strconv.ParseInt(count, 10, 64)
	if err != nil || limit <= 0 {
		return 0, 0, fmt.Errorf("rate limit %q must start with a positive number", raw)
	}
	switch strings.ToLower(unit) {
	case "s", "sec", "second":
		return limit, time.Second, nil
	case "m", "min", "minute":
		return limit, time.Minute, nil
	case "h", "hour":
		return limit, time.Hour, nil
	case "d", "day":
		return limit, 24 * time.Hour, nil
	default:
		return 0, 0, fmt.Errorf("rate limit %q must end with /second, /minute, /hour, or /day", raw)
	}
}
