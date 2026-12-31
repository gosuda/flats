package notebook

import (
	"bytes"
	"encoding/json"
	"fmt"
	"iter"
)

type Operator string

const (
	Contains       Operator = "contains"
	DoesNotContain Operator = "does not contain"
	Is             Operator = "is"
	IsNot          Operator = "is not"
	IsEmpty        Operator = "is empty"
	IsNotEmpty     Operator = "is not empty"
	Equal          Operator = "="
	NotEqual       Operator = "≠"
	Less           Operator = "<"
	LessEqual      Operator = "≤"
	Greater        Operator = ">"
	GreaterEqual   Operator = "≥"
	IsAnyOf        Operator = "is any of"
	Before         Operator = "before"
	After          Operator = "after"
	OnOrBefore     Operator = "on or before"
	OnOrAfter      Operator = "on or after"
	IsChecked      Operator = "is checked"
	IsNotChecked   Operator = "is not checked"
)

func (op Operator) NeedsValue() bool {
	return op != IsEmpty && op != IsNotEmpty && op != IsChecked && op != IsNotChecked
}

func ValidateOperator(t PropertyType, op Operator) error {
	if err := t.Validate(); err != nil {
		return err
	}
	if t != CheckboxType && (op == IsEmpty || op == IsNotEmpty) {
		return nil
	}
	valid := false
	switch t {
	case TitleType, TextType, URLType:
		valid = op == Contains || op == DoesNotContain || op == Is || op == IsNot
	case NumberType:
		valid = op == Equal || op == NotEqual || op == Less || op == LessEqual || op == Greater || op == GreaterEqual
	case SelectType:
		valid = op == Is || op == IsNot || op == IsAnyOf
	case MultiSelectType:
		valid = op == Contains || op == DoesNotContain
	case DateType:
		valid = op == Is || op == Before || op == After || op == OnOrBefore || op == OnOrAfter
	case CheckboxType:
		valid = op == IsChecked || op == IsNotChecked
	}
	if !valid {
		return fmt.Errorf("operator %q is invalid for %s", op, t)
	}
	return nil
}

func validOperator(op Operator) bool {
	for _, t := range []PropertyType{TitleType, TextType, NumberType, SelectType, MultiSelectType, DateType, CheckboxType, URLType} {
		if ValidateOperator(t, op) == nil {
			return true
		}
	}
	return false
}

type Filter struct {
	Property Target          `json:"property"`
	Op       Operator        `json:"op"`
	Value    json.RawMessage `json:"value,omitempty"`
}

func (f *Filter) UnmarshalJSON(data []byte) error {
	if err := requiredFields(data, "property", "op"); err != nil {
		return err
	}
	type wire Filter
	var v wire
	if err := strictDecode(data, &v); err != nil {
		return err
	}
	if err := Filter(v).Validate(); err != nil {
		return err
	}
	value, err := canonicalFilterValue(v.Op, v.Value)
	if err != nil {
		return err
	}
	v.Value = value
	*f = Filter(v)
	return nil
}

// options returns the options that the value of f names, in its order.
func (f Filter) options() (targets []Target, err error) {
	switch value := bytes.TrimSpace(f.Value); {
	case f.Op == IsAnyOf:
		err = json.Unmarshal(value, &targets)
	case bytes.HasPrefix(value, []byte("{")):
		targets = make([]Target, 1)
		err = json.Unmarshal(value, &targets[0])
	}
	return targets, err
}

// Targets returns every property and option that f names.
func (f Filter) Targets() ([]Target, error) {
	options, err := f.options()
	return append([]Target{f.Property}, options...), err
}

// keys yields the properties that v sorts and filters by, once for each use.
func (v ViewDef) keys() iter.Seq[Target] {
	return func(yield func(Target) bool) {
		for _, s := range v.Sort {
			if !yield(s.Property) {
				return
			}
		}
		for _, f := range v.Filter {
			if !yield(f.Property) {
				return
			}
		}
	}
}

// queried returns the properties that v sorts or filters by.
func (v ViewDef) queried() map[ID]bool {
	ids := map[ID]bool{}
	for t := range v.keys() {
		if t.Ref != nil {
			ids[t.Ref.ID] = true
		}
	}
	return ids
}

// queries tells whether v sorts or filters by the property id.
func (v ViewDef) queries(id ID) bool {
	for t := range v.keys() {
		if t.Ref != nil && t.Ref.ID == id {
			return true
		}
	}
	return false
}

func canonicalFilterValue(op Operator, raw json.RawMessage) (json.RawMessage, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	switch op {
	case Equal, NotEqual, Less, LessEqual, Greater, GreaterEqual:
		var d Decimal
		if err := strictDecode(raw, &d); err != nil {
			return nil, err
		}
		return json.Marshal(d)
	default:
		var value any
		if err := strictDecode(raw, &value); err != nil {
			return nil, err
		}
		return CanonicalJSON(value)
	}
}

func (f Filter) MarshalJSON() ([]byte, error) {
	if err := f.Validate(); err != nil {
		return nil, err
	}
	raw, err := canonicalFilterValue(f.Op, f.Value)
	if err != nil {
		return nil, err
	}
	f.Value = raw
	type wire Filter
	return json.Marshal(wire(f))
}

func (f Filter) Validate() error {
	if err := f.Property.ValidateKind(PropertyKind); err != nil {
		return err
	}
	if !validOperator(f.Op) {
		return fmt.Errorf("unknown operator %q", f.Op)
	}
	if f.Op.NeedsValue() != (len(f.Value) > 0) {
		return fmt.Errorf("operator %q value presence mismatch", f.Op)
	}
	switch f.Op {
	case Equal, NotEqual, Less, LessEqual, Greater, GreaterEqual:
		var d Decimal
		return strictDecode(f.Value, &d)
	case Before, After, OnOrBefore, OnOrAfter:
		var d CalendarDate
		return strictDecode(f.Value, &d)
	case IsAnyOf:
		var values []Target
		if err := strictDecode(f.Value, &values); err != nil {
			return err
		}
		for _, value := range values {
			if err := value.ValidateKind(OptionKind); err != nil {
				return err
			}
		}
		return nil
	}
	if len(f.Value) > 0 {
		var v any
		if err := strictDecode(f.Value, &v); err != nil {
			return err
		}
		switch x := v.(type) {
		case string:
			if err := validateText(x); err != nil {
				return err
			}
		case map[string]any:
			var t Target
			if err := strictDecode(f.Value, &t); err != nil {
				return err
			}
			return t.ValidateKind(OptionKind)
		case []any:
			return fmt.Errorf("option sets require is any of")
		default:
			return fmt.Errorf("filter value must be text, decimal, date, or option reference")
		}
	}
	return nil
}

func (f Filter) ValidateFor(t PropertyType) error {
	if err := f.Validate(); err != nil {
		return err
	}
	if err := ValidateOperator(t, f.Op); err != nil {
		return err
	}
	if !f.Op.NeedsValue() {
		return nil
	}
	switch t {
	case TitleType, TextType, URLType:
		var s string
		return strictDecode(f.Value, &s)
	case NumberType:
		var d Decimal
		return strictDecode(f.Value, &d)
	case DateType:
		var d CalendarDate
		return strictDecode(f.Value, &d)
	case SelectType:
		if f.Op == IsAnyOf {
			var ts []Target
			if err := strictDecode(f.Value, &ts); err != nil {
				return err
			}
			if ts == nil {
				return fmt.Errorf("expected option array")
			}
			return nil
		}
		fallthrough
	case MultiSelectType:
		var target Target
		if err := strictDecode(f.Value, &target); err != nil {
			return err
		}
		return target.ValidateKind(OptionKind)
	}
	return fmt.Errorf("invalid filter operand")
}

type StoredFilter struct {
	Property ID              `json:"property"`
	Op       Operator        `json:"op"`
	Value    json.RawMessage `json:"value,omitempty"`
}

func (f *StoredFilter) UnmarshalJSON(data []byte) error {
	if err := requiredFields(data, "property", "op"); err != nil {
		return err
	}
	type wire StoredFilter
	var v wire
	if err := strictDecode(data, &v); err != nil {
		return err
	}
	raw, err := canonicalFilterValue(v.Op, v.Value)
	if err != nil {
		return err
	}
	v.Value = raw
	*f = StoredFilter(v)
	return nil
}

func (f StoredFilter) MarshalJSON() ([]byte, error) {
	raw, err := canonicalFilterValue(f.Op, f.Value)
	if err != nil {
		return nil, err
	}
	f.Value = raw
	type wire StoredFilter
	return json.Marshal(wire(f))
}

func wireFilterToStored(raw json.RawMessage, id func(Target) (ID, error)) (json.RawMessage, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var value any
	if err := strictDecode(raw, &value); err != nil {
		return nil, err
	}
	convert := func(raw []byte) (any, error) {
		var t Target
		if err := strictDecode(raw, &t); err != nil {
			return nil, err
		}
		p, err := id(t)
		if err != nil {
			return nil, err
		}
		return struct {
			Option ID `json:"option"`
		}{p}, nil
	}
	switch value.(type) {
	case map[string]any:
		v, err := convert(raw)
		if err != nil {
			return nil, err
		}
		return json.Marshal(v)
	case []any:
		var entries []json.RawMessage
		if err := strictDecode(raw, &entries); err != nil {
			return nil, err
		}
		values := []any{}
		for _, entry := range entries {
			v, err := convert(entry)
			if err != nil {
				return nil, err
			}
			values = append(values, v)
		}
		return json.Marshal(values)
	default:
		return append(json.RawMessage{}, raw...), nil
	}
}

func storedFilterToWire(raw json.RawMessage, target func(ID) (Target, error)) (json.RawMessage, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var value any
	if err := strictDecode(raw, &value); err != nil {
		return nil, err
	}
	convert := func(raw []byte) (Target, error) {
		var w struct {
			Option ID `json:"option"`
		}
		if err := requiredFields(raw, "option"); err != nil {
			return Target{}, err
		}
		if err := strictDecode(raw, &w); err != nil {
			return Target{}, err
		}
		if err := w.Option.ValidateKind(OptionKind); err != nil {
			return Target{}, err
		}
		return target(w.Option)
	}
	switch value.(type) {
	case map[string]any:
		v, err := convert(raw)
		if err != nil {
			return nil, err
		}
		return json.Marshal(v)
	case []any:
		var entries []json.RawMessage
		if err := strictDecode(raw, &entries); err != nil {
			return nil, err
		}
		values := []Target{}
		for _, entry := range entries {
			v, err := convert(entry)
			if err != nil {
				return nil, err
			}
			values = append(values, v)
		}
		return json.Marshal(values)
	default:
		return append(json.RawMessage{}, raw...), nil
	}
}
