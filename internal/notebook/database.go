package notebook

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"
)

func (e *edit) applyDatabase(op Operation) (bool, error) {
	previous := e.component
	defer func() { e.component = previous }()
	switch op := op.(type) {
	case *CreateDatabaseOp:
		return true, e.createDatabase(op)
	case *SetDatabaseTitleOp:
		record, err := e.resolve(op.Database, DatabaseKind)
		if err != nil {
			return true, err
		}
		data := record.Item.Data.(Database)
		if err := e.schemaLimit(utf8.RuneCountInString(data.Title), utf8.RuneCountInString(op.Title), MaxTitleCodePoints); err != nil {
			return true, err
		}
		data.Title = op.Title
		record.Item.Data = data
		return true, e.dbWrite(record, TitleGroup)
	case *CreateRowOp:
		return true, e.createRow(op)
	case *SetCellOp:
		record, err := e.resolve(op.Row, RowKind)
		if err != nil {
			return true, err
		}
		return true, e.setCell(record, op.Cell)
	case *MoveRowsOp:
		return true, e.moveRows(op)
	case *DeleteRowsOp:
		records, err := e.dbSelectedRows(op.Rows)
		if err != nil {
			return true, err
		}
		if len(records) > 0 {
			e.component = records[0].Item.ID()
		}
		if err := e.dropBodies(recordIDs(records)); err != nil {
			return true, err
		}
		for _, record := range records {
			if err := e.dbDelete(record); err != nil {
				return true, err
			}
		}
		return true, nil
	default:
		return e.applySchema(op)
	}
}

func (e *edit) createDatabase(op *CreateDatabaseOp) error {
	page, parent, err := e.blockDestination(op.Place)
	if err != nil {
		return err
	}
	if page.Kind() == RowKind {
		return databaseInRow()
	}
	position, err := e.place(BlockKind, page, parent, op.Place.Before, op.Place.After, nil)
	if err != nil {
		return err
	}
	name := "Name"
	if op.TitlePropertyName != nil {
		name = *op.TitlePropertyName
	}
	if err := e.schemaLimit(0, utf8.RuneCountInString(name), MaxNameCodePoints); err != nil {
		return err
	}
	if err := e.schemaLimit(0, utf8.RuneCountInString(op.Title), MaxTitleCodePoints); err != nil {
		return err
	}
	var count int
	if err := e.tx.QueryRowContext(e.ctx, `SELECT count(*) FROM items WHERE kind='database' AND alive=1`).Scan(&count); err != nil {
		return err
	}
	if err := e.schemaLimit(count, count+1, MaxDatabases); err != nil {
		return err
	}
	databaseID := op.ProposedID
	if databaseID == nil {
		id, err := NewID(DatabaseKind)
		if err != nil {
			return err
		}
		databaseID = &id
	}
	e.component = *databaseID
	block, err := e.newItem(BlockKind, CreateFields{Ref: op.BlockRef, ProposedID: op.BlockProposedID}, Block{Page: page, Parent: parent, Position: position, Content: Content{Kind: InlineDatabase, Database: *databaseID}})
	if err != nil {
		return err
	}
	database, err := e.newItem(DatabaseKind, CreateFields{Ref: op.Ref, ProposedID: databaseID}, Database{Block: block.Item.ID(), Title: op.Title, PropertyOrder: []ID{}, ViewOrder: []ID{}})
	if err != nil {
		return err
	}
	title, err := e.newItem(PropertyKind, CreateFields{Ref: op.Ref + ".title", ProposedID: op.TitlePropertyProposedID}, Property{Database: database.Item.ID(), Definition: PropertyDef{Name: name, Type: TitleType}, OptionOrder: []ID{}})
	if err != nil {
		return err
	}
	view, err := e.newItem(ViewKind, CreateFields{Ref: op.Ref + ".view", ProposedID: op.ViewProposedID}, View{Database: database.Item.ID(), Definition: StoredView{Name: "Table", Display: StoredDisplay{Layout: "table", Visible: []ID{title.Item.ID()}, Widths: []StoredWidth{}}, Sort: []StoredSort{}, Filter: []StoredFilter{}}})
	if err != nil {
		return err
	}
	data := database.Item.Data.(Database)
	data.PropertyOrder, data.ViewOrder = []ID{title.Item.ID()}, []ID{view.Item.ID()}
	database.Item.Data = data
	return e.dbWrite(database, PropertyOrderGroup, ViewOrderGroup)
}

func dbEmpty(typ PropertyType) CellValue {
	value := CellValue{Type: typ}
	switch typ {
	case TitleType, TextType:
		value.Value = ""
	case MultiSelectType:
		value.Value = []ID{}
	case CheckboxType:
		value.Value = false
	}
	return value
}

func (e *edit) dbMembers(database ID, kind Kind) ([]itemRecord, error) {
	switch kind {
	case PropertyKind:
		return e.records(`SELECT p.id FROM properties p JOIN items i ON i.id=p.id WHERE p.database_id=? AND i.alive=1 ORDER BY p.id`, database)
	case ViewKind:
		return e.records(`SELECT v.id FROM views v JOIN items i ON i.id=v.id WHERE v.database_id=? AND i.alive=1 ORDER BY v.id`, database)
	case RowKind:
		return e.dbRows(database)
	default:
		return nil, invalidStructure()
	}
}

func (e *edit) dbRows(database ID) ([]itemRecord, error) {
	return e.records(`SELECT r.id FROM rows r JOIN items i ON i.id=r.id WHERE r.database_id=? AND i.alive=1 ORDER BY r.position,r.id`, database)
}

// rowPlaces returns only the identity and the place of each row, in order.
func (e *edit) rowPlaces(database ID) ([]itemRecord, error) {
	var places []itemRecord
	err := eachRow(e.ctx, e.tx, `SELECT r.id,i.inc,r.position FROM rows r JOIN items i ON i.id=r.id WHERE r.database_id=? AND i.alive=1 ORDER BY r.position,r.id`, func(rows *sql.Rows) error {
		var id ID
		var inc, position string
		if err := rows.Scan(&id, &inc, &position); err != nil {
			return err
		}
		n, err := parseDBDecimal(inc)
		if err != nil {
			return err
		}
		places = append(places, itemRecord{Item: Item{Ref: Ref{ID: id, Inc: Incarnation(n)}, Data: Row{Database: database, Position: position}}, Alive: true})
		return nil
	}, database)
	return places, err
}

func (e *edit) dbOwner(record itemRecord) (ID, error) {
	switch data := record.Item.Data.(type) {
	case Database:
		return record.Item.ID(), nil
	case Property:
		return data.Database, nil
	case Row:
		return data.Database, nil
	case View:
		return data.Database, nil
	case Option:
		property, err := loadRecord(e.ctx, e.tx, data.Property)
		if err != nil {
			return "", err
		}
		return property.Item.Data.(Property).Database, nil
	}
	return "", invalidStructure()
}

func (e *edit) dbWrite(record itemRecord, groups ...GroupKey) error {
	database, err := e.dbOwner(record)
	if err != nil {
		return err
	}
	if err := e.dbTrackLineage(database); err != nil {
		return err
	}
	if previous, err := loadRecord(e.ctx, e.tx, record.Item.ID()); err == nil {
		record.Aggregate = max(record.Aggregate, previous.Aggregate)
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err := e.write(record, groups...); err != nil {
		return err
	}
	if original, ok := e.oldPlaces[record.Item.ID()]; ok && record.Item.Kind() == RowKind {
		change := e.changes[record.Item.ID()]
		if change.Before != nil {
			before := change.Before.Item.Data.(Row)
			before.Position = original.Data.(Row).Position
			change.Before.Item.Data = before
			e.changes[record.Item.ID()] = change
		}
	}
	return e.dbBump(database)
}

func (e *edit) dbBump(database ID) error {
	if err := e.dbTrackLineage(database); err != nil {
		return err
	}
	owner, err := e.dbRaise(database)
	if err != nil {
		return err
	}
	e.noteEffect(owner)
	return nil
}

// dbRaise raises the versions of a database and its page.
func (e *edit) dbRaise(database ID) (itemRecord, error) {
	owner, err := loadRecord(e.ctx, e.tx, database)
	if err != nil {
		return owner, err
	}
	before := owner
	owner.Aggregate = max(owner.Aggregate, Version(e.seq))
	owner.Item.Ver = max(owner.Item.Ver, owner.Aggregate)
	if err := e.put(&before, owner); err != nil {
		return owner, err
	}
	block, err := loadRecord(e.ctx, e.tx, owner.Item.Data.(Database).Block)
	if err != nil {
		return owner, err
	}
	return owner, e.bumpPage(block.Item.Data.(Block).Page)
}

func (e *edit) dbTrackLineage(database ID) error {
	if e.session == "" {
		return nil
	}
	if _, ok := e.dbLineage[database]; ok {
		return nil
	}
	owner, err := loadRecord(e.ctx, e.tx, database)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if e.dbLineage == nil {
		e.dbLineage = map[ID]undoAggregate{}
	}
	e.dbLineage[database] = undoAggregate{Ref: owner.Item.Ref, Before: owner.Item.Ver}
	block, err := loadRecord(e.ctx, e.tx, owner.Item.Data.(Database).Block)
	if err != nil {
		return err
	}
	pageID := block.Item.Data.(Block).Page
	if _, ok := e.dbLineage[pageID]; ok {
		return nil
	}
	page, err := loadRecord(e.ctx, e.tx, pageID)
	if err != nil {
		return err
	}
	e.dbLineage[pageID] = undoAggregate{Ref: page.Item.Ref, Before: e.versionBefore(page.Item)}
	return nil
}

// versionBefore is the version that an item had before the unit. What belongs
// to a page or a database raises its version before the unit writes it.
func (e *edit) versionBefore(item Item) Version {
	if version, ok := e.pageBefore[item.ID()]; ok {
		return version
	}
	if edge, ok := e.dbLineage[item.ID()]; ok && item.Kind() == DatabaseKind {
		return edge.Before
	}
	if change, ok := e.changes[item.ID()]; ok && change.Before != nil {
		return change.Before.Item.Ver
	}
	return item.Ver
}

func (e *edit) dbAttachLineage(entry *undoEntry) error {
	entry.Aggregates = nil
	if len(e.dbLineage) == 0 {
		return nil
	}
	contributors := map[ID]map[int]bool{}
	add := func(id ID, ci int) {
		if contributors[id] == nil {
			contributors[id] = map[int]bool{}
		}
		contributors[id][ci] = true
	}
	homes := map[ID][]ID{}
	for ci, component := range entry.Components {
		for _, part := range component.Parts {
			for _, state := range []*itemRecord{part.Desired, &part.Written} {
				if state == nil {
					continue
				}
				owners, err := e.lineageOwners(*state, homes)
				if err != nil {
					return err
				}
				for _, owner := range owners {
					add(owner, ci)
				}
			}
		}
	}
	for _, id := range slices.Sorted(maps.Keys(e.dbLineage)) {
		edge := e.dbLineage[id]
		owner, err := loadRecord(e.ctx, e.tx, id)
		if err != nil {
			return err
		}
		if !owner.Alive || owner.Item.Ref != edge.Ref {
			continue
		}
		edge.Written = owner.Item.Ver
		edge.Components = slices.Sorted(maps.Keys(contributors[id]))
		if len(edge.Components) != 0 {
			entry.Aggregates = append(entry.Aggregates, edge)
		}
	}
	return nil
}

// lineageOwners names the page and the database whose version an item raises.
// The map keeps the answer for each database and row.
func (e *edit) lineageOwners(record itemRecord, homes map[ID][]ID) ([]ID, error) {
	var owner ID
	switch data := record.Item.Data.(type) {
	case Page:
		return []ID{record.Item.ID()}, nil
	case Block:
		if data.Page.Kind() == PageKind {
			return []ID{data.Page}, nil
		}
		owner = data.Page
	default:
		var err error
		if owner, err = e.dbOwner(record); err != nil {
			return nil, err
		}
	}
	if owners, ok := homes[owner]; ok {
		return owners, nil
	}
	database, page := owner, ID("")
	var err error
	if owner.Kind() == RowKind {
		database, page, err = rowHome(e.ctx, e.tx, owner)
	} else {
		page, err = e.databasePage(owner)
	}
	if err != nil {
		return nil, err
	}
	homes[owner] = []ID{database, page}
	return homes[owner], nil
}

func (e *edit) dbDelete(record itemRecord) error {
	record.Alive, record.DeletedAt = false, e.seq
	return e.dbWrite(record)
}

func (e *edit) dbOrder(owner itemRecord, targets []Target, current []ID, kind Kind) ([]ID, []string, error) {
	order, removed := []ID{}, []string{}
	seen := map[ID]bool{}
	keys := map[string]bool{}
	for _, target := range targets {
		key := targetKey(target)
		if keys[key] {
			return nil, nil, invalidStructure()
		}
		keys[key] = true
		record, err := e.resolve(target, kind)
		if err != nil {
			var failure *editFailure
			if e.browser && errors.As(err, &failure) && failure.Reason == "gone" {
				removed = append(removed, "gone:"+targetKey(target))
				continue
			}
			return nil, nil, err
		}
		id := record.Item.ID()
		if seen[id] || !slices.Contains(current, id) {
			return nil, nil, invalidStructure()
		}
		seen[id] = true
		order = append(order, id)
	}
	for _, id := range current {
		if !seen[id] {
			order = append(order, id)
		}
	}
	if kind == PropertyKind {
		title := ID("")
		for _, id := range current {
			property, err := loadRecord(e.ctx, e.tx, id)
			if err != nil {
				return nil, nil, err
			}
			if property.Item.Data.(Property).Definition.Type == TitleType {
				title = id
				break
			}
		}
		index := slices.Index(order, title)
		if index != 0 {
			if !e.browser && seen[title] {
				return nil, nil, invalidStructure()
			}
			order = append([]ID{title}, slices.Delete(slices.Clone(order), index, index+1)...)
			if e.browser {
				removed = append(removed, "title_position")
			}
		}
	}
	return order, removed, nil
}

func (e *edit) dbNotice(view ID, removed []string) error {
	if len(removed) == 0 {
		return nil
	}
	if view != "" {
		existing := []string{}
		var raw string
		err := e.tx.QueryRowContext(e.ctx, `SELECT removed FROM view_notices WHERE view_id=? AND seq=?`, view, sequenceString(e.seq)).Scan(&raw)
		if err == nil {
			if err := json.Unmarshal([]byte(raw), &existing); err != nil {
				return err
			}
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		existing = append(existing, removed...)
		encoded, err := json.Marshal(existing)
		if err != nil {
			return err
		}
		if _, err := e.tx.ExecContext(e.ctx, `INSERT INTO view_notices(view_id,seq,removed) VALUES(?,?,?) ON CONFLICT(view_id,seq) DO UPDATE SET removed=excluded.removed`, view, sequenceString(e.seq), string(encoded)); err != nil {
			return err
		}
	}
	if !e.browser {
		e.result.Warnings = append(e.result.Warnings, Warning{Code: "view_adjusted", Path: string(view), Message: strings.Join(removed, ", ")})
		return nil
	}
	if !slices.ContainsFunc(e.result.Results, func(r operationResult) bool { return r.Index == e.index && r.Status == "adjusted" }) {
		e.result.Results = append(e.result.Results, operationResult{Index: e.index, Status: "adjusted", Reason: "schema"})
	}
	return nil
}

func (e *edit) dbInput(database ID, input CellInput) (ID, CellValue, error) {
	property, err := e.resolve(input.Property, PropertyKind)
	if err != nil {
		return "", CellValue{}, err
	}
	data := property.Item.Data.(Property)
	if data.Database != database {
		return "", CellValue{}, invalidStructure()
	}
	value := CellValue{Type: data.Definition.Type}
	switch {
	case input.Value.Null:
		value.Value = nil
	case input.Value.Text != nil:
		value.Value = *input.Value.Text
	case input.Value.Bool != nil:
		value.Value = *input.Value.Bool
	case input.Value.Option != nil:
		option, err := e.resolve(*input.Value.Option, OptionKind)
		if err != nil {
			return "", value, err
		}
		if option.Item.Data.(Option).Property != property.Item.ID() {
			return "", value, invalidStructure()
		}
		value.Value = option.Item.ID()
	case input.Value.Options != nil:
		ids := []ID{}
		for _, target := range input.Value.Options {
			option, err := e.resolve(target, OptionKind)
			if err != nil {
				return "", value, err
			}
			if option.Item.Data.(Option).Property != property.Item.ID() {
				return "", value, invalidStructure()
			}
			ids = append(ids, option.Item.ID())
		}
		value.Value = ids
	default:
		return "", value, schemaFailure("value")
	}
	canonical, err := value.Canonical()
	if err != nil {
		return "", value, schemaFailure("value")
	}
	return property.Item.ID(), canonical, nil
}

func (e *edit) setCell(record itemRecord, input CellInput) error {
	row := record.Item.Data.(Row)
	property, value, err := e.dbInput(row.Database, input)
	if err != nil {
		return err
	}
	previous, ok := row.Cells[property]
	if !ok {
		previous = dbEmpty(value.Type)
	}
	if err := e.dbCellLimit(previous, value); err != nil {
		return err
	}
	row.Cells = maps.Clone(row.Cells)
	row.Cells[property] = value
	record.Item.Data = row
	return e.dbWrite(record, CellGroup(property))
}

func (e *edit) dbCellLimit(before, after CellValue) error {
	length := func(value CellValue) int {
		switch text := value.Value.(type) {
		case string:
			return utf8.RuneCountInString(text)
		case Decimal:
			return len(text)
		}
		return 0
	}
	if err := e.schemaLimit(length(before), length(after), MaxCellCodePoints); err != nil {
		return err
	}
	if after.Type == URLType && after.Value != nil {
		old := 0
		if before.Type == URLType && before.Value != nil {
			old = len(before.Value.(string))
		}
		return e.schemaLimit(old, len(after.Value.(string)), MaxURLBytes)
	}
	return nil
}

func (e *edit) createRow(op *CreateRowOp) error {
	owner, err := e.resolve(op.Database, DatabaseKind)
	if err != nil {
		return err
	}
	if !e.deferAdmission {
		rows, err := e.rowPlaces(owner.Item.ID())
		if err != nil {
			return err
		}
		if err := e.schemaLimit(len(rows), len(rows)+1, MaxRowsPerDatabase); err != nil {
			return err
		}
	}
	position, err := e.dbPlace(owner.Item.ID(), op.Before, nil, nil)
	if err != nil {
		return err
	}
	cells := map[ID]CellValue{}
	if op.View != nil {
		view, err := e.resolve(*op.View, ViewKind)
		if err != nil {
			return err
		}
		data := view.Item.Data.(View)
		if data.Database != owner.Item.ID() {
			return invalidStructure()
		}
		defaults, err := e.dbDefaults(data)
		if err != nil {
			return err
		}
		cells = defaults
	}
	seen := map[ID]bool{}
	for _, input := range op.Cells {
		property, value, err := e.dbInput(owner.Item.ID(), input)
		if err != nil {
			return err
		}
		if seen[property] {
			return invalidStructure()
		}
		seen[property] = true
		if err := e.dbCellLimit(dbEmpty(value.Type), value); err != nil {
			return err
		}
		cells[property] = value
	}
	row, err := e.newItem(RowKind, op.CreateFields, Row{Database: owner.Item.ID(), Position: position, Cells: cells})
	if err != nil {
		return err
	}
	e.component = row.Item.ID()
	// Creation was recorded before the component identity was known.
	change := e.changes[row.Item.ID()]
	change.Component = e.component
	e.changes[row.Item.ID()] = change
	return e.dbWrite(row)
}

func (e *edit) dbDefaults(view View) (map[ID]CellValue, error) {
	defaults := map[ID]CellValue{}
	conflicts := map[ID]bool{}
	filters := []Filter{}
	for _, stored := range view.Definition.Filter {
		// A group says what a row may be and not what it is. The host has no day
		// for a new row, so a condition on today says nothing here.
		if stored.Any != nil || stored.Op == IsRelative {
			continue
		}
		filter, err := stored.wire(func(id ID) (Target, error) { return Target{Ref: &Ref{ID: id, Inc: 1}}, nil })
		if err != nil {
			return nil, err
		}
		filters = append(filters, filter)
	}
	for _, filter := range filters {
		if filter.Op != Is && filter.Op != IsChecked {
			continue
		}
		id := filter.Property.Ref.ID
		property, err := loadRecord(e.ctx, e.tx, id)
		if err != nil {
			return nil, err
		}
		typ := property.Item.Data.(Property).Definition.Type
		value := CellValue{Type: typ}
		switch typ {
		case TitleType, TextType, URLType:
			var text string
			if err := json.Unmarshal(filter.Value, &text); err != nil {
				return nil, err
			}
			value.Value = text
		case SelectType:
			options, err := filter.options()
			if err != nil {
				return nil, err
			}
			value.Value = options[0].Ref.ID
		case DateType:
			var date CalendarDate
			if err := json.Unmarshal(filter.Value, &date); err != nil {
				return nil, err
			}
			value.Value = date
		case CheckboxType:
			value.Value = true
		default:
			continue
		}
		if value.Validate() != nil {
			conflicts[id] = true
			continue
		}
		if _, exists := defaults[id]; !exists {
			defaults[id] = value
		}
	}
	for property, value := range defaults {
		column := dbQueryColumn{id: property, typ: value.Type}
		for _, filter := range filters {
			if filter.Property.Ref.ID != property {
				continue
			}
			if !column.matches(column.value(value), column.condition(filter)) {
				conflicts[property] = true
				break
			}
		}
	}
	for id := range conflicts {
		delete(defaults, id)
	}
	return defaults, nil
}

func (e *edit) dbSelectedRows(targets []Target) ([]itemRecord, error) {
	records := []itemRecord{}
	seen := map[ID]bool{}
	var database ID
	for _, target := range targets {
		record, err := e.resolve(target, RowKind)
		if err != nil {
			return nil, err
		}
		owner := record.Item.Data.(Row).Database
		if database != "" && database != owner {
			return nil, invalidStructure()
		}
		database = owner
		if seen[record.Item.ID()] {
			return nil, invalidStructure()
		}
		seen[record.Item.ID()] = true
		records = append(records, record)
	}
	slices.SortFunc(records, func(a, b itemRecord) int {
		if cmp := strings.Compare(a.Item.Data.(Row).Position, b.Item.Data.(Row).Position); cmp != 0 {
			return cmp
		}
		return strings.Compare(string(a.Item.ID()), string(b.Item.ID()))
	})
	return records, nil
}

// dbPlace finds a key for a row before or after another one, or at the end. The
// rows in exclude are the ones that move, so they do not count.
func (e *edit) dbPlace(database ID, before, after *Target, exclude map[ID]bool) (string, error) {
	left, right, err := e.rowGap(database, before, after, exclude)
	if err != nil {
		return "", err
	}
	position, err := positionBetween(left, right)
	if err == nil && len(position) <= MaxPositionBytes {
		return position, nil
	}
	if err := e.rekeyRows(database, exclude); err != nil {
		return "", err
	}
	if left, right, err = e.rowGap(database, before, after, exclude); err != nil {
		return "", err
	}
	return positionBetween(left, right)
}

// rowGap gives the keys on both sides of a place. A side without a row is empty.
func (e *edit) rowGap(database ID, before, after *Target, exclude map[ID]bool) (left, right string, err error) {
	if before == nil && after == nil {
		left, err = e.rowBeside(database, "", nil, exclude)
		return left, "", err
	}
	side, anchor := "<", before
	if after != nil {
		side, anchor = ">", after
	}
	record, err := e.resolve(*anchor, RowKind)
	if err != nil {
		return "", "", err
	}
	row := record.Item.Data.(Row)
	if row.Database != database || exclude[record.Item.ID()] {
		return "", "", invalidStructure()
	}
	beside, err := e.rowBeside(database, side, []any{row.Position, record.Item.ID()}, exclude)
	if after != nil {
		return row.Position, beside, err
	}
	return beside, row.Position, err
}

var errRowFound = errors.New("the row is found")

// rowBeside gives the key of the nearest living row before ("<") or after (">")
// a key and id, or of the last row if side is empty.
func (e *edit) rowBeside(database ID, side string, from []any, exclude map[ID]bool) (position string, err error) {
	where, order := "", "DESC"
	if side != "" {
		where = `AND (r.position,r.id)` + side + `(?,?)`
	}
	if side == ">" {
		order = "ASC"
	}
	err = eachRow(e.ctx, e.tx, `SELECT r.id,r.position FROM rows r CROSS JOIN items i ON i.id=r.id WHERE r.database_id=? `+where+` AND i.alive=1 ORDER BY r.position `+order+`,r.id `+order, func(rows *sql.Rows) error {
		var id ID
		var key string
		if err := rows.Scan(&id, &key); err != nil || exclude[id] {
			return err
		}
		position = key
		return errRowFound
	}, append([]any{database}, from...)...)
	if errors.Is(err, errRowFound) {
		err = nil
	}
	return position, err
}

// rekeyRows gives the rows of a table short keys with the same space between
// them.
func (e *edit) rekeyRows(database ID, exclude map[ID]bool) error {
	rows, err := e.dbRows(database)
	if err != nil {
		return err
	}
	rows = slices.DeleteFunc(rows, func(r itemRecord) bool { return exclude[r.Item.ID()] })
	positions := rebalancePositions(len(rows))
	for i, record := range rows {
		if e.oldPlaces == nil {
			e.oldPlaces = map[ID]Item{}
		}
		if _, exists := e.oldPlaces[record.Item.ID()]; !exists {
			e.oldPlaces[record.Item.ID()] = record.Item
		}
		before := record
		row := record.Item.Data.(Row)
		row.Position = positions[i]
		record.Item.Data = row
		if err := e.put(&before, record); err != nil {
			return err
		}
		e.noteEffect(record)
	}
	return nil
}

func (e *edit) moveRows(op *MoveRowsOp) error {
	records, err := e.dbSelectedRows(op.Rows)
	if err != nil || len(records) == 0 {
		return err
	}
	e.component = records[0].Item.ID()
	database := records[0].Item.Data.(Row).Database
	exclude := map[ID]bool{}
	for _, r := range records {
		exclude[r.Item.ID()] = true
	}
	before, after := op.Before, (*Target)(nil)
	for _, record := range records {
		position, err := e.dbPlace(database, before, after, exclude)
		if err != nil {
			return err
		}
		// A rekey of this row in an earlier placement is not a logical move.
		record, err = loadRecord(e.ctx, e.tx, record.Item.ID())
		if err != nil {
			return err
		}
		row := record.Item.Data.(Row)
		row.Position = position
		record.Item.Data = row
		if err := e.dbWrite(record, PlaceGroup); err != nil {
			return err
		}
		delete(exclude, record.Item.ID())
		ref := record.Item.Ref
		after = &Target{Ref: &ref}
		before = nil
	}
	return nil
}

func (e *edit) deleteDatabaseOf(block ID) error {
	record, err := loadRecord(e.ctx, e.tx, block)
	if err != nil {
		return err
	}
	data := record.Item.Data.(Block)
	if data.Content.Kind != InlineDatabase {
		return nil
	}
	previous := e.component
	if e.component == "" {
		e.component = block
	}
	defer func() { e.component = previous }()
	database, err := loadRecord(e.ctx, e.tx, data.Content.Database)
	if err != nil {
		return err
	}
	for _, kind := range []Kind{PropertyKind, RowKind, ViewKind} {
		members, err := e.dbMembers(database.Item.ID(), kind)
		if err != nil {
			return err
		}
		if kind == RowKind {
			if err := e.dropBodies(recordIDs(members)); err != nil {
				return err
			}
		}
		for _, member := range members {
			if property, ok := member.Item.Data.(Property); ok {
				for _, id := range property.OptionOrder {
					option, err := loadRecord(e.ctx, e.tx, id)
					if err != nil {
						return err
					}
					if err := e.dbDelete(option); err != nil {
						return err
					}
				}
			}
			if err := e.dbDelete(member); err != nil {
				return err
			}
		}
	}
	return e.dbDelete(database)
}

func (e *edit) copyDatabase(source ID, ownerCopy ID, remap map[ID]ID) error {
	database, err := loadRecord(e.ctx, e.tx, source)
	if err != nil {
		return err
	}
	if !database.Alive || database.Item.Kind() != DatabaseKind {
		return gone()
	}
	owner, err := loadRecord(e.ctx, e.tx, ownerCopy)
	if err != nil {
		return err
	}
	if !owner.Alive || owner.Item.Kind() != BlockKind {
		return invalidStructure()
	}
	records := []itemRecord{database}
	for _, kind := range []Kind{PropertyKind, RowKind, ViewKind} {
		members, err := e.dbMembers(source, kind)
		if err != nil {
			return err
		}
		records = append(records, members...)
		if kind == PropertyKind {
			for _, member := range members {
				for _, id := range member.Item.Data.(Property).OptionOrder {
					option, err := loadRecord(e.ctx, e.tx, id)
					if err != nil {
						return err
					}
					records = append(records, option)
				}
			}
		}
		if kind == RowKind {
			blocks, err := e.bodies(recordIDs(members))
			if err != nil {
				return err
			}
			records = append(records, blocks...)
		}
	}
	for _, record := range records {
		if _, ok := remap[record.Item.ID()]; ok {
			continue
		}
		id, err := NewID(record.Item.Kind())
		if err != nil {
			return err
		}
		remap[record.Item.ID()] = id
	}
	remap[database.Item.Data.(Database).Block] = ownerCopy
	copies, err := remapCopies(records, remap, nil, e.seq, databaseRemapper{})
	if err != nil {
		return err
	}
	previous := e.component
	e.component = ownerCopy
	defer func() { e.component = previous }()
	for i, copy := range copies {
		var allocated int
		if err := e.tx.QueryRowContext(e.ctx, `SELECT count(*) FROM allocated_ids WHERE id=?`, copy.Item.ID()).Scan(&allocated); err != nil {
			return err
		}
		if allocated != 0 {
			return schemaFailure("allocated_id")
		}
		write := e.dbWrite
		if copy.inBody() {
			write = e.write
		}
		if err := write(copy); err != nil {
			return err
		}
		e.result.Copies = append(e.result.Copies, copyMapping{Index: e.index, Source: records[i].Item.Ref, Ref: copy.Item.Ref, Ver: copy.Item.Ver})
	}
	block := owner.Item.Data.(Block)
	block.Content = Content{Kind: InlineDatabase, Database: remap[source]}
	owner.Item.Data = block
	return e.write(owner, ContentGroup)
}

// checkDatabases refuses an invalid database after a step. All databases were
// valid before it. A row depends only on the properties and options of its
// database, and the schema depends on no row.
func (e *edit) checkDatabases(changed []itemStep) error {
	schemas := map[ID]bool{} // true if the rows can have become invalid too
	rows := map[ID][]itemRecord{}
	for _, step := range changed {
		for _, state := range step.states() {
			switch data := state.Item.Data.(type) {
			case Page:
			case Block:
				if data.Content.Kind == InlineDatabase {
					schemas[data.Content.Database] = schemas[data.Content.Database]
				}
			case Row:
				if state == step.now {
					rows[data.Database] = append(rows[data.Database], *state)
				}
			default:
				database, err := e.dbOwner(*state)
				if err != nil {
					return err
				}
				schemas[database] = schemas[database] || step.breaksCells()
			}
		}
	}
	databases, err := loadRecords(e.ctx, e.tx, slices.Concat(slices.Collect(maps.Keys(schemas)), slices.Collect(maps.Keys(rows))))
	if err != nil {
		return err
	}
	for _, id := range slices.Sorted(maps.Keys(databases)) {
		if !databases[id].Alive {
			continue
		}
		var schema databaseSchema
		all, whole := schemas[id]
		if whole {
			schema, err = e.checkSchema(databases[id])
		} else {
			schema, err = e.cellSchema(id, rows[id])
		}
		if err != nil {
			return err
		}
		if all {
			if rows[id], err = e.dbRows(id); err != nil {
				return err
			}
		}
		if err := schema.checkRows(rows[id]); err != nil {
			return err
		}
	}
	return nil
}

// breaksCells reports whether rows that did not change can have become
// invalid: a property lost something that a cell can name. The options that a
// cell can name are those in the order of its property. What came takes nothing
// away from a cell.
func (s itemStep) breaksCells() bool {
	if s.before == nil {
		return false
	}
	before, ok := s.before.Item.Data.(Property)
	if !ok || s.now == nil {
		return ok
	}
	now := s.now.Item.Data.(Property)
	return before.Database != now.Database || before.Definition.Type != now.Definition.Type ||
		slices.ContainsFunc(before.OptionOrder, func(id ID) bool { return !slices.Contains(now.OptionOrder, id) })
}

// databaseSchema is what the cells of a row are checked against.
type databaseSchema struct {
	properties map[ID]PropertyDef
	options    map[ID]map[ID]bool
}

func (s databaseSchema) add(property ID, data Property) {
	s.properties[property] = data.Definition
	s.options[property] = map[ID]bool{}
	for _, id := range data.OptionOrder {
		s.options[property][id] = true
	}
}

func (s databaseSchema) checkRows(rows []itemRecord) error {
	for _, row := range rows {
		for property, cell := range row.Item.Data.(Row).Cells {
			definition, ok := s.properties[property]
			if !ok || definition.Type != cell.Type {
				return invalidStructure()
			}
			var options []ID
			switch value := cell.Value.(type) {
			case ID:
				options = []ID{value}
			case []ID:
				options = value
			}
			for _, id := range options {
				if !s.options[property][id] {
					return invalidStructure()
				}
			}
		}
	}
	return nil
}

// cellSchema loads only the properties that the cells of the rows name.
func (e *edit) cellSchema(database ID, rows []itemRecord) (databaseSchema, error) {
	schema := databaseSchema{map[ID]PropertyDef{}, map[ID]map[ID]bool{}}
	named := map[ID]bool{}
	for _, row := range rows {
		for property := range row.Item.Data.(Row).Cells {
			named[property] = true
		}
	}
	properties, err := loadRecords(e.ctx, e.tx, slices.Collect(maps.Keys(named)))
	if err != nil {
		return schema, err
	}
	for id, property := range properties {
		if data := property.Item.Data.(Property); property.Alive && data.Database == database {
			schema.add(id, data)
		}
	}
	return schema, nil
}

// checkSchema checks the owner block, the properties, the options and the
// views of a database.
func (e *edit) checkSchema(record itemRecord) (databaseSchema, error) {
	schema := databaseSchema{map[ID]PropertyDef{}, map[ID]map[ID]bool{}}
	id, database := record.Item.ID(), record.Item.Data.(Database)
	owner, err := loadRecord(e.ctx, e.tx, database.Block)
	if err != nil {
		return schema, err
	}
	block, ok := owner.Item.Data.(Block)
	if !ok || !owner.Alive || block.Content.Kind != InlineDatabase || block.Content.Database != id {
		return schema, invalidStructure()
	}
	properties, err := e.dbMembers(id, PropertyKind)
	if err != nil {
		return schema, err
	}
	title := ID("")
	var ordered []ID
	for _, property := range properties {
		data := property.Item.Data.(Property)
		schema.add(property.Item.ID(), data)
		ordered = append(ordered, data.OptionOrder...)
		if data.Definition.Type == TitleType {
			if title != "" {
				return schema, invalidStructure()
			}
			title = property.Item.ID()
		}
	}
	options, err := loadRecords(e.ctx, e.tx, ordered)
	if err != nil {
		return schema, err
	}
	for _, property := range properties {
		for _, id := range property.Item.Data.(Property).OptionOrder {
			option, ok := options[id]
			if !ok {
				return schema, fmt.Errorf("notebook.db option %s: %w", id, sql.ErrNoRows)
			}
			if !option.Alive || option.Item.Data.(Option).Property != property.Item.ID() {
				return schema, invalidStructure()
			}
		}
	}
	if title == "" || len(database.PropertyOrder) != len(properties) || database.PropertyOrder[0] != title {
		return schema, invalidStructure()
	}
	for _, id := range database.PropertyOrder {
		if _, ok := schema.properties[id]; !ok {
			return schema, invalidStructure()
		}
	}
	views, err := e.dbMembers(id, ViewKind)
	if err != nil {
		return schema, err
	}
	if len(views) == 0 || len(views) != len(database.ViewOrder) {
		return schema, invalidStructure()
	}
	for _, view := range views {
		if !slices.Contains(database.ViewOrder, view.Item.ID()) {
			return schema, invalidStructure()
		}
		if err := schema.checkView(view.Item.Data.(View)); err != nil {
			return schema, err
		}
	}
	return schema, nil
}

func (s databaseSchema) checkView(view View) error {
	wire, err := view.Definition.Wire(func(id ID) (Ref, error) { return Ref{ID: id, Inc: 1}, nil })
	if err != nil {
		return err
	}
	if err := wire.ValidateSchema(s.properties); err != nil {
		return invalidStructure()
	}
	for filter := range conditions(wire.Filter) {
		typ := s.properties[filter.Property.Ref.ID].Type
		if !filter.Op.NeedsValue() || typ != SelectType && typ != MultiSelectType {
			continue
		}
		targets, err := filter.options()
		if err != nil {
			return err
		}
		for _, target := range targets {
			if !s.options[filter.Property.Ref.ID][target.Ref.ID] {
				return invalidStructure()
			}
		}
	}
	return nil
}

func makeDatabaseUndoEntry(e *edit, changes map[ID]itemChange) (undoEntry, error) {
	return makeUndoComponents(e, changes, map[undoList]map[ID]undoNeighbors{})
}

func makeDatabaseUndoComponents(e *edit, changes map[ID]itemChange, neighbors map[undoList]map[ID]undoNeighbors, bound bool) (undoEntry, error) {
	entry := undoEntry{}
	var component undoComponent
	bodies, err := e.newBodies(changes)
	if err != nil {
		return entry, err
	}
	listed := map[ID]bool{}
	for _, body := range bodies {
		for _, id := range body {
			listed[id] = true
		}
	}
	for _, id := range slices.Sorted(maps.Keys(changes)) {
		if listed[id] {
			continue
		}
		change := changes[id]
		part := undoPart{Desired: change.Before, Written: change.After, Groups: slices.Clone(change.Groups), Body: bodies[id]}
		if id.Kind() == RowKind && part.Desired != nil && part.Desired.Alive && !part.Written.Alive {
			component.Held += e.dropped[id]
		}
		structural := bound || len(changes) > 1 || change.Before == nil || !change.Before.Alive || !change.After.Alive || slices.Contains(change.Groups, PlaceGroup)
		if structural && change.Before != nil && change.Before.Alive && (id.Kind() == RowKind || id.Kind() == PageKind || id.Kind() == BlockKind) {
			page, parent, _ := undoPlace(change.Before.Item)
			key := undoList{Kind: id.Kind(), Page: page}
			if parent != nil {
				key.Parent = *parent
			}
			if row, ok := change.Before.Item.Data.(Row); ok {
				key.Page = row.Database
			}
			if neighbors[key] == nil {
				var list map[ID]undoNeighbors
				var err error
				if id.Kind() == RowKind {
					list, err = e.dbOldNeighbors(change.Before.Item, e.changes)
				} else {
					list, err = undoOldNeighbors(e, change.Before.Item, e.changes)
				}
				if err != nil {
					return entry, err
				}
				neighbors[key] = list
			}
			part.Neighbors = neighbors[key][id]
		}
		if !structural {
			for _, group := range change.Groups {
				single := part
				single.Groups = []GroupKey{group}
				entry.Components = append(entry.Components, undoComponent{Parts: []undoPart{single}})
			}
		} else {
			component.Parts = append(component.Parts, part)
		}
	}
	if len(component.Parts) > 0 {
		entry.Components = append(entry.Components, component)
	}
	return entry, nil
}

func (e *edit) dbOldNeighbors(item Item, changes map[ID]itemChange) (map[ID]undoNeighbors, error) {
	row := item.Data.(Row)
	records, err := e.rowPlaces(row.Database)
	if err != nil {
		return nil, err
	}
	byID := map[ID]Item{}
	for _, record := range records {
		byID[record.Item.ID()] = record.Item
	}
	for id, change := range changes {
		delete(byID, id)
		if change.Before != nil && change.Before.Alive {
			if before, ok := change.Before.Item.Data.(Row); ok && before.Database == row.Database {
				byID[id] = change.Before.Item
			}
		}
	}
	for id, original := range e.oldPlaces {
		if before, ok := original.Data.(Row); ok && before.Database == row.Database {
			if _, changed := changes[id]; !changed {
				byID[id] = original
			}
		}
	}
	list := slices.Collect(maps.Values(byID))
	slices.SortFunc(list, func(a, b Item) int {
		if cmp := strings.Compare(a.Data.(Row).Position, b.Data.(Row).Position); cmp != 0 {
			return cmp
		}
		return strings.Compare(string(a.ID()), string(b.ID()))
	})
	neighbors := make(map[ID]undoNeighbors, len(list))
	for i, value := range list {
		var result undoNeighbors
		if i > 0 {
			ref := list[i-1].Ref
			result.After = &ref
		}
		if i+1 < len(list) {
			ref := list[i+1].Ref
			result.Before = &ref
		}
		neighbors[value.ID()] = result
	}
	return neighbors, nil
}

func databaseUndoGroups(item Item) []GroupKey {
	switch data := item.Data.(type) {
	case Database:
		return []GroupKey{TitleGroup, PropertyOrderGroup, ViewOrderGroup}
	case Property:
		return []GroupKey{DefinitionGroup, OptionOrderGroup}
	case Option, View:
		return []GroupKey{DefinitionGroup}
	case Row:
		groups := []GroupKey{PlaceGroup}
		for _, id := range slices.Sorted(maps.Keys(data.Cells)) {
			groups = append(groups, CellGroup(id))
		}
		return groups
	default:
		return undoOwnGroups(item)
	}
}

func (e *edit) databaseUndoGuard(component undoComponent, start map[ID]itemRecord, missing map[ID]bool) (string, error) {
	deleting, named, going := map[ID]bool{}, map[ID]bool{}, map[ID]bool{}
	var rows []undoPart
	for _, part := range component.Parts {
		id := part.Written.Item.ID()
		named[id] = true
		current, ok := start[id]
		if missing[id] || !ok || current.Item.Ref.Inc != part.incarnation() || current.Alive != part.Written.Alive {
			return "missing", nil
		}
		if !current.Alive {
			if current.DeletedAt != part.Written.DeletedAt {
				return "later", nil
			}
			continue
		}
		groups := part.Groups
		going[id] = part.leaves()
		if part.deletes() {
			groups = databaseUndoGroups(current.Item)
			deleting[id], going[id] = true, true
			if part.Overtaken || guardedVersion(current.Item) != part.itemVersion() {
				return "later", nil
			}
			if id.Kind() == RowKind {
				rows = append(rows, part)
				for _, block := range part.Body {
					going[block] = true
				}
			}
		}
		for _, group := range groups {
			got, err := current.Item.GroupVersion(group)
			if err != nil {
				return "", err
			}
			want, err := part.version(group)
			if err != nil {
				return "", err
			}
			if got != want {
				return "later", nil
			}
		}
	}
	for _, row := range rows {
		if reason, err := e.bodyGuard(row, named); err != nil || reason != "" {
			return reason, err
		}
	}
	for id := range deleting {
		var query string
		args := []any{id}
		switch id.Kind() {
		case PageKind:
			query = `SELECT p.id FROM pages p JOIN items i ON i.id=p.id WHERE i.alive=1 AND p.parent=? UNION ALL SELECT b.id FROM blocks b JOIN items i ON i.id=b.id WHERE i.alive=1 AND b.page=?`
			args = append(args, id)
		case BlockKind:
			query = `SELECT b.id FROM blocks b JOIN items i ON i.id=b.id WHERE i.alive=1 AND b.parent=? UNION ALL SELECT d.id FROM databases d JOIN items i ON i.id=d.id WHERE i.alive=1 AND d.block=?`
			args = append(args, id)
		case DatabaseKind:
			query = `SELECT p.id FROM properties p JOIN items i ON i.id=p.id WHERE i.alive=1 AND p.database_id=? UNION ALL SELECT r.id FROM rows r JOIN items i ON i.id=r.id WHERE i.alive=1 AND r.database_id=? UNION ALL SELECT v.id FROM views v JOIN items i ON i.id=v.id WHERE i.alive=1 AND v.database_id=?`
			args = append(args, id, id)
		case PropertyKind:
			query = `SELECT o.id FROM options o JOIN items i ON i.id=o.id WHERE i.alive=1 AND o.property_id=?`
		default:
			continue
		}
		children, err := queryIDs(e.ctx, e.tx, query, args...)
		if err != nil {
			return "", err
		}
		for _, child := range children {
			if !going[child] {
				return "later", nil
			}
		}
	}
	return "", nil
}

func databaseUndoAssignGroup(current *Item, desired Item, group GroupKey) error {
	switch data := current.Data.(type) {
	case Database:
		before := desired.Data.(Database)
		switch group {
		case TitleGroup:
			data.Title = before.Title
		case PropertyOrderGroup:
			data.PropertyOrder = slices.Clone(before.PropertyOrder)
		case ViewOrderGroup:
			data.ViewOrder = slices.Clone(before.ViewOrder)
		default:
			return invalidStructure()
		}
		current.Data = data
	case Property:
		before := desired.Data.(Property)
		switch group {
		case DefinitionGroup:
			data.Definition = before.Definition
		case OptionOrderGroup:
			data.OptionOrder = slices.Clone(before.OptionOrder)
		default:
			return invalidStructure()
		}
		current.Data = data
	case Option:
		if group != DefinitionGroup {
			return invalidStructure()
		}
		current.Data = desired.Data.(Option)
	case View:
		if group != DefinitionGroup {
			return invalidStructure()
		}
		current.Data = desired.Data.(View)
	case Row:
		if !strings.HasPrefix(string(group), "cell:") {
			return invalidStructure()
		}
		id := ID(strings.TrimPrefix(string(group), "cell:"))
		data.Cells = maps.Clone(data.Cells)
		if value, ok := desired.Data.(Row).Cells[id]; ok {
			data.Cells[id] = value
		} else {
			delete(data.Cells, id)
		}
		current.Data = data
	default:
		return undoAssignGroup(current, desired, group)
	}
	return nil
}

func (e *edit) applyDatabaseUndoComponent(component undoComponent) error {
	// Temporarily tombstone name-bearing items so swaps never collide in the live index.
	// Keep the real before-images; staging is not an inverse effect.
	staged := map[ID]itemRecord{}
	for _, part := range component.Parts {
		kind := part.Written.Item.Kind()
		if databaseUndoKind(kind) {
			database, err := e.dbOwner(part.Written)
			if err != nil {
				return err
			}
			if err := e.dbTrackLineage(database); err != nil {
				return err
			}
		}
		if kind == PropertyKind || kind == OptionKind {
			record, err := loadRecord(e.ctx, e.tx, part.Written.Item.ID())
			if err != nil {
				return err
			}
			staged[record.Item.ID()] = record
			before := record
			record.Alive, record.DeletedAt = false, e.seq
			if err := e.put(&before, record); err != nil {
				return err
			}
		}
	}
	names := map[struct {
		Owner ID
		Name  string
	}]bool{}
	for _, part := range component.Parts {
		if kind := part.Written.Item.Kind(); kind != PropertyKind && kind != OptionKind {
			continue
		}
		if part.Desired == nil || !part.Desired.Alive {
			continue
		}
		current, err := loadRecord(e.ctx, e.tx, part.Written.Item.ID())
		if err != nil {
			return err
		}
		item := current.Item
		if !part.Written.Alive {
			item = part.Desired.Item
		} else if slices.Contains(part.Groups, DefinitionGroup) {
			if err := databaseUndoAssignGroup(&item, part.Desired.Item, DefinitionGroup); err != nil {
				return err
			}
		}
		var owner ID
		var name string
		switch data := item.Data.(type) {
		case Property:
			owner, name = data.Database, data.Definition.Name
		case Option:
			owner, name = data.Property, data.Name
		default:
			continue
		}
		key := struct {
			Owner ID
			Name  string
		}{owner, name}
		if names[key] {
			return invalidStructure()
		}
		names[key] = true
		if err := e.schemaName(owner, item.ID(), name, item.Kind()); err != nil {
			return err
		}
	}

	reviving := map[ID]bool{}
	var came, gone []ID // rows
	for _, part := range component.Parts {
		id := part.Written.Item.ID()
		if part.revives() {
			reviving[id] = true
		}
		if id.Kind() == RowKind && part.revives() {
			came = append(came, id)
		}
		if id.Kind() == RowKind && part.deletes() {
			gone = append(gone, id)
		}
	}
	for _, part := range component.Parts {
		current, err := loadRecord(e.ctx, e.tx, part.Written.Item.ID())
		if err != nil {
			return err
		}
		if original, ok := staged[current.Item.ID()]; ok {
			current = original
		}
		if part.deletes() {
			if current.Alive && current.inBody() && slices.Contains(gone, current.Item.Data.(Block).Page) {
				continue // it goes with its row below
			}
			current.Alive, current.DeletedAt = false, e.seq
		} else if !part.Written.Alive {
			current = *part.Desired
			current.Alive, current.DeletedAt = true, 0
			current.Item.Ref.Inc = Incarnation(e.seq)
			current.Item.V = map[GroupKey]Version{}
			current.Item.Ver, current.Aggregate = Version(e.seq), Version(e.seq)
		} else {
			for _, group := range part.Groups {
				if group != PlaceGroup {
					if err := databaseUndoAssignGroup(&current.Item, part.Desired.Item, group); err != nil {
						return err
					}
				}
			}
		}
		groups := slices.DeleteFunc(slices.Clone(part.Groups), func(group GroupKey) bool { return group == PlaceGroup })
		if err := e.write(current, groups...); err != nil {
			return err
		}
		if original, ok := staged[current.Item.ID()]; ok {
			change := e.changes[current.Item.ID()]
			change.Before = &original
			e.changes[current.Item.ID()] = change
		}
	}
	if err := e.reviveBodies(came); err != nil {
		return err
	}
	places := slices.DeleteFunc(slices.Clone(component.Parts), func(part undoPart) bool {
		return part.deletes() || (part.Written.Alive && !slices.Contains(part.Groups, PlaceGroup)) || (part.Written.Item.Kind() != RowKind && part.Written.Item.Kind() != BlockKind && part.Written.Item.Kind() != PageKind)
	})
	slices.SortStableFunc(places, func(a, b undoPart) int {
		position := func(part undoPart) string {
			if row, ok := part.Desired.Item.Data.(Row); ok {
				return row.Position
			}
			_, _, p := undoPlace(part.Desired.Item)
			return p
		}
		if cmp := strings.Compare(position(a), position(b)); cmp != 0 {
			return cmp
		}
		return strings.Compare(string(a.Written.Item.ID()), string(b.Written.Item.ID()))
	})
	for _, part := range places {
		if part.Written.Item.Kind() != RowKind {
			if err := undoRestorePlace(e, part, reviving); err != nil {
				return err
			}
			continue
		}
		row := part.Desired.Item.Data.(Row)
		owner, err := loadRecord(e.ctx, e.tx, row.Database)
		if err != nil {
			return err
		}
		if !owner.Alive {
			return invalidStructure()
		}
		anchor := func(ref *Ref) (*Target, error) {
			if ref == nil {
				return nil, nil
			}
			record, err := loadRecord(e.ctx, e.tx, ref.ID)
			if errors.Is(err, sql.ErrNoRows) {
				return nil, nil
			}
			if err != nil {
				return nil, err
			}
			if !record.Alive || record.Item.Data.(Row).Database != row.Database || (!reviving[ref.ID] && record.Item.Ref != *ref) {
				return nil, nil
			}
			return &Target{Ref: &record.Item.Ref}, nil
		}
		after, err := anchor(part.Neighbors.After)
		if err != nil {
			return err
		}
		var before *Target
		if after == nil {
			before, err = anchor(part.Neighbors.Before)
			if err != nil {
				return err
			}
		}
		position, err := e.dbPlace(row.Database, before, after, map[ID]bool{part.Written.Item.ID(): true})
		if err != nil {
			return err
		}
		current, err := loadRecord(e.ctx, e.tx, part.Written.Item.ID())
		if err != nil {
			return err
		}
		data := current.Item.Data.(Row)
		data.Position = position
		current.Item.Data = data
		if err := e.dbWrite(current, PlaceGroup); err != nil {
			return err
		}
	}
	// Blocks that the undo moves out of these rows are elsewhere now.
	if err := e.dropBodies(gone); err != nil {
		return err
	}
	databases := map[ID]bool{}
	for _, part := range component.Parts {
		record, err := loadRecord(e.ctx, e.tx, part.Written.Item.ID())
		if err != nil {
			return err
		}
		if record.Item.Kind() != PageKind && record.Item.Kind() != BlockKind {
			database, err := e.dbOwner(record)
			if err != nil {
				return err
			}
			databases[database] = true
		}
	}
	for database := range databases {
		record, err := loadRecord(e.ctx, e.tx, database)
		if err != nil {
			return err
		}
		if err := e.dbBump(record.Item.ID()); err != nil {
			return err
		}
	}
	return nil
}

type databaseRemapper struct{}

func (databaseRemapper) Remap(data ItemData, ids map[ID]ID) (ItemData, error) {
	id := func(source ID) ID {
		if target, ok := ids[source]; ok {
			return target
		}
		return source
	}
	order := func(source []ID) []ID {
		result := make([]ID, len(source))
		for i, value := range source {
			result[i] = id(value)
		}
		return result
	}
	switch value := data.(type) {
	case Database:
		value.Block = id(value.Block)
		value.PropertyOrder = order(value.PropertyOrder)
		value.ViewOrder = order(value.ViewOrder)
		return value, nil
	case Property:
		value.Database = id(value.Database)
		value.OptionOrder = order(value.OptionOrder)
		return value, nil
	case Option:
		value.Property = id(value.Property)
		return value, nil
	case Row:
		value.Database = id(value.Database)
		cells := map[ID]CellValue{}
		for property, cell := range value.Cells {
			if cell.Type == SelectType && cell.Value != nil {
				cell.Value = id(cell.Value.(ID))
			}
			if cell.Type == MultiSelectType {
				mapped := order(cell.Value.([]ID))
				slices.Sort(mapped)
				cell.Value = mapped
			}
			cells[id(property)] = cell
		}
		value.Cells = cells
		return value, nil
	case View:
		value.Database = id(value.Database)
		wire, err := value.Definition.Wire(func(source ID) (Ref, error) { return Ref{ID: source, Inc: 1}, nil })
		if err != nil {
			return nil, err
		}
		remapTarget := func(target Target) Target { ref := *target.Ref; ref.ID = id(ref.ID); return Target{Ref: &ref} }
		for i, target := range wire.Display.Visible {
			wire.Display.Visible[i] = remapTarget(target)
		}
		for i := range wire.Display.Widths {
			wire.Display.Widths[i].Property = remapTarget(wire.Display.Widths[i].Property)
		}
		if wire.Display.GroupBy != nil {
			target := remapTarget(*wire.Display.GroupBy)
			wire.Display.GroupBy = &target
		}
		for i := range wire.Sort {
			wire.Sort[i].Property = remapTarget(wire.Sort[i].Property)
		}
		for i := range wire.Filter {
			stored, err := wire.Filter[i].stored(func(target Target) (ID, error) { return id(target.Ref.ID), nil })
			if err != nil {
				return nil, err
			}
			wire.Filter[i], err = stored.wire(func(source ID) (Target, error) { return Target{Ref: &Ref{ID: source, Inc: 1}}, nil })
			if err != nil {
				return nil, err
			}
		}
		definition, err := StoreView(wire)
		if err != nil {
			return nil, err
		}
		value.Definition = definition
		return value, nil
	}
	return nil, invalidStructure()
}
