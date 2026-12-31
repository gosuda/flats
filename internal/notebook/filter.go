package notebook

import (
	"bytes"
	"encoding/json"
	"fmt"
	"iter"
	"slices"
	"strings"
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

	// These need filterSchema, see isNew.
	IsNoneOf       Operator = "is none of"
	ContainsAnyOf  Operator = "contains any of"
	ContainsAllOf  Operator = "contains all of"
	ContainsNoneOf Operator = "contains none of"
	IsBetween      Operator = "is between"
	IsRelative     Operator = "is relative to today"
)

// An operand is what the value of an operator is. The operator tells it, and
// not the form of the JSON: a list can hold options, numbers or days, and an
// object an option or a period.
type operand int

const (
	noOperand      operand = iota
	oneOperand             // a text or a day, or an option as an object
	decimalOperand         // a number
	dayOperand             // a day with or without a time
	optionsOperand         // a list of options
	pairOperand            // two numbers or two days, see parsePair
	periodOperand          // a period around today, see parsePeriod
)

var operators = func() map[Operator]operatorRule {
	texts := []PropertyType{TitleType, TextType, URLType}
	number, date := []PropertyType{NumberType}, []PropertyType{DateType}
	one, several := []PropertyType{SelectType}, []PropertyType{MultiSelectType}
	return map[Operator]operatorRule{
		IsEmpty:        {noOperand, slices.Concat(texts, number, date, one, several)},
		IsNotEmpty:     {noOperand, slices.Concat(texts, number, date, one, several)},
		IsChecked:      {noOperand, []PropertyType{CheckboxType}},
		IsNotChecked:   {noOperand, []PropertyType{CheckboxType}},
		Is:             {oneOperand, slices.Concat(texts, one, date)},
		IsNot:          {oneOperand, slices.Concat(texts, one)},
		Contains:       {oneOperand, slices.Concat(texts, several)},
		DoesNotContain: {oneOperand, slices.Concat(texts, several)},
		Equal:          {decimalOperand, number},
		NotEqual:       {decimalOperand, number},
		Less:           {decimalOperand, number},
		LessEqual:      {decimalOperand, number},
		Greater:        {decimalOperand, number},
		GreaterEqual:   {decimalOperand, number},
		Before:         {dayOperand, date},
		After:          {dayOperand, date},
		OnOrBefore:     {dayOperand, date},
		OnOrAfter:      {dayOperand, date},
		IsAnyOf:        {optionsOperand, one},
		IsNoneOf:       {optionsOperand, one},
		ContainsAnyOf:  {optionsOperand, several},
		ContainsAllOf:  {optionsOperand, several},
		ContainsNoneOf: {optionsOperand, several},
		IsBetween:      {pairOperand, slices.Concat(number, date)},
		IsRelative:     {periodOperand, date},
	}
}()

type operatorRule struct {
	operand operand
	types   []PropertyType
}

func (op Operator) operand() operand { return operators[op].operand }

func (op Operator) NeedsValue() bool { return op.operand() != noOperand }

func ValidateOperator(t PropertyType, op Operator) error {
	if err := t.Validate(); err != nil {
		return err
	}
	if !slices.Contains(operators[op].types, t) {
		return fmt.Errorf("operator %q is invalid for %s", op, t)
	}
	return nil
}

// Filter is a condition on a property, or a group. One part of an Any must
// hold. A part is a condition, or an All, whose conditions must all hold.
type Filter struct {
	Property Target          `json:"property,omitzero"`
	Op       Operator        `json:"op,omitempty"`
	Value    json.RawMessage `json:"value,omitempty"`
	Any      []Filter        `json:"any,omitempty"`
	All      []Filter        `json:"all,omitempty"`
}

// StoredFilter is a Filter that names its property and options by id.
type StoredFilter struct {
	Property ID              `json:"property,omitempty"`
	Op       Operator        `json:"op,omitempty"`
	Value    json.RawMessage `json:"value,omitempty"`
	Any      []StoredFilter  `json:"any,omitempty"`
	All      []StoredFilter  `json:"all,omitempty"`
}

// filterFields refuses the JSON of a filter with the fields of two forms.
func filterFields(data []byte) error {
	var fields map[string]json.RawMessage
	if err := strictDecode(data, &fields); err != nil {
		return err
	}
	for _, group := range []string{"any", "all"} {
		if _, ok := fields[group]; ok {
			return onlyFields(fields, group)
		}
	}
	return requiredFields(data, "property", "op")
}

func (f *Filter) UnmarshalJSON(data []byte) error {
	if err := filterFields(data); err != nil {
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

func (f *StoredFilter) UnmarshalJSON(data []byte) error {
	if err := filterFields(data); err != nil {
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

// canonicalFilterValue gives equal values the same bytes.
func canonicalFilterValue(op Operator, raw json.RawMessage) (json.RawMessage, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	switch op.operand() {
	case decimalOperand:
		var d Decimal
		if err := strictDecode(raw, &d); err != nil {
			return nil, err
		}
		return json.Marshal(d)
	case pairOperand:
		p, err := parsePair(raw)
		if err != nil {
			return nil, err
		}
		return json.Marshal([]string{p.low, p.high})
	default:
		var value any
		if err := strictDecode(raw, &value); err != nil {
			return nil, err
		}
		return CanonicalJSON(value)
	}
}

// parts returns what a group holds, and nil for a condition.
func (f Filter) parts() []Filter {
	if f.Any != nil {
		return f.Any
	}
	return f.All
}

// Validate checks f without the schema: its form and the form of its values.
func (f Filter) Validate() error {
	parts := f.parts()
	if parts == nil {
		return f.validateCondition()
	}
	if f.Any != nil && f.All != nil || f.Property != (Target{}) || f.Op != "" || len(f.Value) > 0 {
		return fmt.Errorf("a filter is a condition, an any or an all")
	}
	if len(parts) < 2 {
		return fmt.Errorf("a group of a filter needs two parts")
	}
	for _, part := range parts {
		if part.Any != nil || f.All != nil && part.All != nil {
			return fmt.Errorf("any holds conditions and all, and all holds conditions")
		}
		if err := part.Validate(); err != nil {
			return err
		}
	}
	return nil
}

func (f Filter) validateCondition() error {
	if err := f.Property.ValidateKind(PropertyKind); err != nil {
		return err
	}
	if _, ok := operators[f.Op]; !ok {
		return fmt.Errorf("unknown operator %q", f.Op)
	}
	if f.Op.NeedsValue() != (len(f.Value) > 0) {
		return fmt.Errorf("operator %q value presence mismatch", f.Op)
	}
	switch f.Op.operand() {
	case decimalOperand:
		var d Decimal
		return strictDecode(f.Value, &d)
	case dayOperand:
		var d CalendarDate
		return strictDecode(f.Value, &d)
	case pairOperand:
		_, err := parsePair(f.Value)
		return err
	case periodOperand:
		_, err := parsePeriod(f.Value)
		return err
	case optionsOperand:
		var values []Target
		if err := strictDecode(f.Value, &values); err != nil {
			return err
		}
		// An empty "is any of" is older than this rule, and matches no row.
		if len(values) == 0 && f.Op != IsAnyOf {
			return fmt.Errorf("operator %q needs an option", f.Op)
		}
		for _, value := range values {
			if err := value.ValidateKind(OptionKind); err != nil {
				return err
			}
		}
	case oneOperand:
		var v any
		if err := strictDecode(f.Value, &v); err != nil {
			return err
		}
		switch x := v.(type) {
		case string:
			return validateText(x)
		case map[string]any:
			var t Target
			if err := strictDecode(f.Value, &t); err != nil {
				return err
			}
			return t.ValidateKind(OptionKind)
		case []any:
			return fmt.Errorf("operator %q takes one value; use the operator for several", f.Op)
		default:
			return fmt.Errorf("filter value must be text, decimal, date, or option reference")
		}
	}
	return nil
}

// ValidateFor checks a condition on a property of type t.
func (f Filter) ValidateFor(t PropertyType) error {
	if err := f.validateCondition(); err != nil {
		return err
	}
	if err := ValidateOperator(t, f.Op); err != nil {
		return err
	}
	switch f.Op.operand() {
	case optionsOperand:
		if bytes.Equal(bytes.TrimSpace(f.Value), []byte("null")) {
			return fmt.Errorf("expected option array")
		}
	case pairOperand:
		if p, err := parsePair(f.Value); err != nil || p.typ != t {
			return fmt.Errorf("operator %q needs two bounds of the type %s", f.Op, t)
		}
	case oneOperand:
		switch t {
		case SelectType, MultiSelectType:
			var target Target
			if err := strictDecode(f.Value, &target); err != nil {
				return err
			}
			return target.ValidateKind(OptionKind)
		case DateType:
			var d CalendarDate
			return strictDecode(f.Value, &d)
		}
		var s string
		return strictDecode(f.Value, &s)
	}
	return nil
}

// options returns the options that the value of a condition names, in its order.
func (f Filter) options() (targets []Target, err error) {
	switch value := bytes.TrimSpace(f.Value); {
	case f.Op.operand() == optionsOperand:
		err = json.Unmarshal(value, &targets)
	case f.Op.operand() == oneOperand && bytes.HasPrefix(value, []byte("{")):
		targets = make([]Target, 1)
		err = json.Unmarshal(value, &targets[0])
	}
	return targets, err
}

// withOptions returns the condition with other options in its value.
func (f Filter) withOptions(targets []Target) (Filter, error) {
	var value any = targets
	if f.Op.operand() == oneOperand {
		value = targets[0]
	}
	raw, err := json.Marshal(value)
	f.Value = raw
	return f, err
}

// conditions yields the conditions of filters, also those in groups.
func conditions(filters []Filter) iter.Seq[Filter] {
	return func(yield func(Filter) bool) { eachCondition(filters, yield) }
}

func eachCondition(filters []Filter, yield func(Filter) bool) bool {
	for _, f := range filters {
		if parts := f.parts(); parts != nil {
			if !eachCondition(parts, yield) {
				return false
			}
		} else if !yield(f) {
			return false
		}
	}
	return true
}

// alternatives returns lists of conditions. f holds if every condition of one
// list holds.
func (f Filter) alternatives() [][]Filter {
	if f.Any == nil {
		return [][]Filter{slices.Collect(conditions([]Filter{f}))}
	}
	lists := make([][]Filter, len(f.Any))
	for i, part := range f.Any {
		lists[i] = slices.Collect(conditions([]Filter{part}))
	}
	return lists
}

// rebuild returns what stands in the list of a view in place of f after change
// saw each of its conditions. change drops a condition with false. A group with
// one part left is that part, and one without parts is gone: it is never
// evaluated, so it is neither always true nor always false.
func (f Filter) rebuild(change func(Filter) (Filter, bool, error)) ([]Filter, error) {
	out, ok, err := f.rebuildPart(change)
	switch {
	case err != nil || !ok:
		return nil, err
	case out.All != nil:
		return out.All, nil // the list holds conditions that must all hold
	}
	return []Filter{out}, nil
}

func (f Filter) rebuildPart(change func(Filter) (Filter, bool, error)) (Filter, bool, error) {
	parts := f.parts()
	if parts == nil {
		return change(f)
	}
	kept := make([]Filter, 0, len(parts))
	for _, part := range parts {
		part, ok, err := part.rebuildPart(change)
		if err != nil {
			return f, false, err
		}
		if ok {
			kept = append(kept, part)
		}
	}
	switch {
	case len(kept) == 0:
		return f, false, nil
	case len(kept) == 1:
		return kept[0], true, nil
	case f.Any != nil:
		return Filter{Any: kept}, true, nil
	}
	return Filter{All: kept}, true, nil
}

// Targets returns every property and option that f names.
func (f Filter) Targets() ([]Target, error) {
	targets := []Target{}
	for c := range conditions([]Filter{f}) {
		options, err := c.options()
		if err != nil {
			return nil, err
		}
		targets = append(append(targets, c.Property), options...)
	}
	return targets, nil
}

// keys yields the properties that v sorts and filters by, once for each use.
func (v ViewDef) keys() iter.Seq[Target] {
	return func(yield func(Target) bool) {
		for _, s := range v.Sort {
			if !yield(s.Property) {
				return
			}
		}
		eachCondition(v.Filter, func(f Filter) bool { return yield(f.Property) })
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

// isNew tells whether f needs filterSchema.
func (f StoredFilter) isNew() bool {
	switch f.Op {
	case IsNoneOf, ContainsAnyOf, ContainsAllOf, ContainsNoneOf, IsBetween, IsRelative:
		return true
	}
	return f.Any != nil || f.All != nil
}

// wire returns f with a reference for each id.
func (f StoredFilter) wire(target func(ID) (Target, error)) (out Filter, err error) {
	if f.Any != nil || f.All != nil {
		each := func(part StoredFilter) (Filter, error) { return part.wire(target) }
		if out.Any, err = convertEach(f.Any, each); err == nil {
			out.All, err = convertEach(f.All, each)
		}
		return out, err
	}
	out.Op = f.Op
	if out.Property, err = target(f.Property); err != nil {
		return out, err
	}
	out.Value, err = convertOptions(f.Op, f.Value, func(raw []byte) (any, error) {
		var w struct {
			Option ID `json:"option"`
		}
		if err := requiredFields(raw, "option"); err != nil {
			return nil, err
		}
		if err := strictDecode(raw, &w); err != nil {
			return nil, err
		}
		if err := w.Option.ValidateKind(OptionKind); err != nil {
			return nil, err
		}
		return target(w.Option)
	})
	return out, err
}

// stored returns f with an id for each reference.
func (f Filter) stored(id func(Target) (ID, error)) (out StoredFilter, err error) {
	if f.parts() != nil {
		each := func(part Filter) (StoredFilter, error) { return part.stored(id) }
		if out.Any, err = convertEach(f.Any, each); err == nil {
			out.All, err = convertEach(f.All, each)
		}
		return out, err
	}
	out.Op = f.Op
	if out.Property, err = id(f.Property); err != nil {
		return out, err
	}
	out.Value, err = convertOptions(f.Op, f.Value, func(raw []byte) (any, error) {
		var t Target
		if err := strictDecode(raw, &t); err != nil {
			return nil, err
		}
		option, err := id(t)
		return struct {
			Option ID `json:"option"`
		}{option}, err
	})
	return out, err
}

func convertEach[A, B any](in []A, convert func(A) (B, error)) ([]B, error) {
	if in == nil {
		return nil, nil
	}
	out := make([]B, len(in))
	for i, a := range in {
		b, err := convert(a)
		if err != nil {
			return nil, err
		}
		out[i] = b
	}
	return out, nil
}

// convertOptions returns the value of a condition with another form of each
// option in it. What names no option stays as it is.
func convertOptions(op Operator, raw json.RawMessage, convert func([]byte) (any, error)) (json.RawMessage, error) {
	switch value := bytes.TrimSpace(raw); {
	case len(value) == 0:
		return nil, nil
	case op.operand() == optionsOperand:
		var entries []json.RawMessage
		if err := strictDecode(value, &entries); err != nil {
			return nil, err
		}
		options := make([]any, len(entries))
		for i, entry := range entries {
			option, err := convert(entry)
			if err != nil {
				return nil, err
			}
			options[i] = option
		}
		return json.Marshal(options)
	case op.operand() == oneOperand && value[0] == '{':
		option, err := convert(value)
		if err != nil {
			return nil, err
		}
		return json.Marshal(option)
	}
	return bytes.Clone(raw), nil
}

// A pair is the value of "is between". Its bounds are two canonical numbers or
// two days, and the text of a bound tells which.
type pair struct {
	typ       PropertyType
	low, high string
}

func parsePair(raw []byte) (pair, error) {
	var bounds []string
	if err := strictDecode(raw, &bounds); err != nil {
		return pair{}, err
	}
	if len(bounds) != 2 {
		return pair{}, fmt.Errorf("%q needs two bounds", IsBetween)
	}
	low, lowErr := ParseDecimal(bounds[0])
	high, highErr := ParseDecimal(bounds[1])
	p := pair{NumberType, string(low), string(high)}
	ordered := lowErr == nil && highErr == nil && dbQueryDecimalCompare(p.low, p.high) <= 0
	if lowErr != nil || highErr != nil {
		first, firstErr := ParseCalendarDate(bounds[0])
		last, lastErr := ParseCalendarDate(bounds[1])
		if firstErr != nil || lastErr != nil {
			return pair{}, fmt.Errorf("%q needs two numbers or two days", IsBetween)
		}
		p = pair{DateType, string(first), string(last)}
		ordered = notAfter(p.low, p.high)
	}
	if !ordered {
		return pair{}, fmt.Errorf("the first bound of %q is above the last", IsBetween)
	}
	return p, nil
}

// notAfter tells whether a day is not after last. A last bound without a time
// stands for its whole day.
func notAfter(day, last string) bool {
	return day <= last || len(last) == len("2006-01-02") && strings.HasPrefix(day, last)
}
