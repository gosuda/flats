package notebook

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"
)

// The functions in this file check or measure the whole notebook. The host
// did this after every edit once. Now it looks only at what an edit changed,
// and the tests compare that with these.

func measureEditUsage(ctx context.Context, tx *sql.Tx) (editUsage, error) {
	usage := editUsage{}
	rows, err := tx.QueryContext(ctx, `SELECT id,data FROM items WHERE alive=1 AND kind IN ('page','block') ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	homes, err := rowHomes(ctx, tx)
	if err != nil {
		return nil, err
	}
	type bucketKey struct {
		Page   ID // or the database of a body
		Bucket byte
	}
	buckets := map[bucketKey]int64{}
	for rows.Next() {
		var id ID
		var raw string
		if err := rows.Scan(&id, &raw); err != nil {
			return nil, err
		}
		if id.Kind() == PageKind {
			var page Page
			if err := strictDecode([]byte(raw), &page); err != nil {
				return nil, err
			}
			usage[usageKey{Metric: "pages"}]++
			usage[usageKey{Owner: id, Metric: "title"}] = int64(utf8.RuneCountInString(page.Title))
			continue
		}
		var block Block
		if err := strictDecode([]byte(raw), &block); err != nil {
			return nil, err
		}
		usage[usageKey{Owner: block.Page, Metric: "blocks"}]++
		text := block.Content.Text
		if block.Content.Kind == Image {
			text = block.Content.Caption
		}
		var characters int64
		for _, run := range text {
			characters += int64(utf8.RuneCountInString(run.Text))
		}
		usage[usageKey{Owner: id, Metric: "text"}] = characters
		usage[usageKey{Owner: id, Metric: "code"}] = int64(utf8.RuneCountInString(block.Content.Code))
		usage[usageKey{Owner: id, Metric: "alt"}] = int64(utf8.RuneCountInString(block.Content.Alt))
		usage[usageKey{Owner: id, Metric: "language"}] = int64(utf8.RuneCountInString(block.Content.Language))
		for _, run := range text {
			if run.Link != nil {
				key := usageKey{Owner: id, Metric: "url"}
				usage[key] = max(usage[key], int64(len(run.Link.URL)))
				usage[usageKey{Owner: id, Metric: "url_excess"}] += max(int64(len(run.Link.URL))-MaxURLBytes, 0)
			}
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal([]byte(raw), &fields); err != nil {
			return nil, err
		}
		fields["id"], err = json.Marshal(id)
		if err != nil {
			return nil, err
		}
		encoded, err := CanonicalJSON(fields)
		if err != nil {
			return nil, err
		}
		hash := sha256.Sum256([]byte(id))
		bucket := bucketKey{Page: block.Page, Bucket: hash[0]}
		owners := []usageKey{{Owner: block.Page, Metric: "page_bytes"}}
		if block.Page.Kind() == RowKind {
			home, row := homes[block.Page], sha256.Sum256([]byte(block.Page))
			bucket = bucketKey{Page: home.database, Bucket: row[0] + hash[0]%16}
			owners = []usageKey{{Owner: home.page, Metric: "page_bytes"}, {Owner: home.database, Metric: "database_bytes"}}
		}
		size := int64(len(encoded)) + 1 // with a comma or the end of the list
		if buckets[bucket] == 0 {
			size++
		}
		buckets[bucket]++
		for _, owner := range owners {
			usage[owner] += size
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if err := measureDatabaseUsage(ctx, tx, usage); err != nil {
		return nil, err
	}
	return usage, nil
}

type rowHomeRecord struct{ database, page ID }

func rowHomes(ctx context.Context, tx *sql.Tx) (map[ID]rowHomeRecord, error) {
	homes := map[ID]rowHomeRecord{}
	err := eachRow(ctx, tx, `SELECT r.id,r.database_id,b.page FROM rows r JOIN databases d ON d.id=r.database_id JOIN blocks b ON b.id=d.block`, func(rows *sql.Rows) error {
		var row ID
		var home rowHomeRecord
		err := rows.Scan(&row, &home.database, &home.page)
		homes[row] = home
		return err
	})
	return homes, err
}

func measureDatabaseUsage(ctx context.Context, tx *sql.Tx, usage editUsage) error {
	pages := map[ID]ID{}
	rows, err := tx.QueryContext(ctx, `SELECT d.id,b.page FROM databases d JOIN items i ON i.id=d.id JOIN blocks b ON b.id=d.block WHERE i.alive=1 ORDER BY d.id`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id, page ID
		if err := rows.Scan(&id, &page); err != nil {
			return err
		}
		pages[id] = page
		usage[usageKey{Metric: "databases"}]++
		data, err := encodeContentSchema(ctx, tx, id)
		if err != nil {
			return err
		}
		usage[usageKey{Owner: page, Metric: "page_bytes"}] += int64(len(data))
		record, err := loadRecord(ctx, tx, id)
		if err != nil {
			return err
		}
		usage[usageKey{Owner: id, Metric: "title"}] = int64(utf8.RuneCountInString(record.Item.Data.(Database).Title))
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	rows, err = tx.QueryContext(ctx, `SELECT id FROM items WHERE alive=1 AND kind IN ('property','option','view','row') ORDER BY id`)
	if err != nil {
		return err
	}
	defer rows.Close()
	type rowBucket struct {
		Database ID
		Bucket   string
	}
	buckets := map[rowBucket]bool{}
	for rows.Next() {
		var id ID
		if err := rows.Scan(&id); err != nil {
			return err
		}
		record, err := loadRecord(ctx, tx, id)
		if err != nil {
			return err
		}
		switch data := record.Item.Data.(type) {
		case Property:
			usage[usageKey{Owner: data.Database, Metric: "properties"}]++
			usage[usageKey{Owner: id, Metric: "name"}] = int64(utf8.RuneCountInString(data.Definition.Name))
		case Option:
			usage[usageKey{Owner: data.Property, Metric: "options"}]++
			usage[usageKey{Owner: id, Metric: "name"}] = int64(utf8.RuneCountInString(data.Name))
		case View:
			usage[usageKey{Owner: data.Database, Metric: "views"}]++
			usage[usageKey{Owner: id, Metric: "name"}] = int64(utf8.RuneCountInString(data.Definition.Name))
		case Row:
			usage[usageKey{Owner: data.Database, Metric: "rows"}]++
			for property, cell := range data.Cells {
				var length int
				switch value := cell.Value.(type) {
				case string:
					length = utf8.RuneCountInString(value)
				case Decimal:
					length = len(value)
				}
				usage[usageKey{Owner: id, Metric: "cell:" + string(property)}] = int64(length)
				if cell.Type == URLType && cell.Value != nil {
					usage[usageKey{Owner: id, Metric: "cell_url:" + string(property)}] = int64(len(cell.Value.(string)))
				}
			}
			fields, err := contentItem(record.Item)
			if err != nil {
				return err
			}
			encoded, err := CanonicalJSON(fields)
			if err != nil {
				return err
			}
			bucket := rowBucket{Database: data.Database, Bucket: contentBucket(id)}
			size := int64(len(encoded))
			if buckets[bucket] {
				size++
			} else {
				size += 2
				buckets[bucket] = true
			}
			usage[usageKey{Owner: data.Database, Metric: "database_bytes"}] += size
			usage[usageKey{Owner: pages[data.Database], Metric: "page_bytes"}] += size
		}
	}
	return rows.Err()
}

func checkEditUsage(ctx context.Context, tx *sql.Tx, before editUsage, configured ...*editLimits) error {
	after, err := measureEditUsage(ctx, tx)
	if err != nil {
		return err
	}
	limits := defaultEditLimits()
	if len(configured) > 0 && configured[0] != nil {
		limits = *configured[0]
	}
	caps := map[string]int64{
		"pages": limits.Pages, "blocks": limits.BlocksPerPage, "page_bytes": limits.PageBytes,
		"text": limits.Text, "code": limits.Code, "alt": limits.Alt, "title": limits.Title,
		"language": limits.Name, "url": limits.URL, "url_excess": 0,
		"databases": limits.Databases, "rows": limits.RowsPerDatabase,
		"properties": limits.PropertiesPerDatabase, "options": limits.OptionsPerProperty,
		"views": limits.ViewsPerDatabase, "database_bytes": limits.DatabaseBytes,
		"name": limits.Name, "cell": limits.Cell, "cell_url": limits.URL,
	}
	for key, value := range after {
		metric, _, _ := strings.Cut(key.Metric, ":")
		if err := CheckAdmission(before[key], value, caps[metric]); err != nil {
			return &editFailure{Status: "refused", Reason: "item_limit", Detail: fmt.Sprintf("%s %s: %v", key.Owner, key.Metric, err)}
		}
	}
	return nil
}

func (e *edit) validateStructure() error {
	nodes := map[ID]treeNode{}
	rows, err := e.tx.QueryContext(e.ctx, `SELECT p.id,p.parent FROM pages p JOIN items i ON i.id=p.id WHERE i.alive=1`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id ID
		var parent *ID
		if err := rows.Scan(&id, &parent); err != nil {
			return errors.Join(err, rows.Close())
		}
		nodes[id] = treeNode{parent: parent}
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	if len(nodes) == 0 {
		return &editFailure{Status: "refused", Reason: "last_page"}
	}
	for id, node := range nodes {
		seen := map[ID]bool{id: true}
		depth := 1
		for node.parent != nil {
			p := *node.parent
			if seen[p] {
				return invalidStructure()
			}
			seen[p] = true
			var ok bool
			node, ok = nodes[p]
			if !ok {
				return invalidStructure()
			}
			depth++
			if depth > MaxPageDepth {
				return invalidStructure()
			}
		}
	}
	// A block has a living page or row. What went with a row has no deletion
	// stamp, and a living row holds nothing like that.
	living := map[ID]bool{}
	if err := eachRow(e.ctx, e.tx, `SELECT id FROM items WHERE kind='row' AND alive=1`, func(rows *sql.Rows) error {
		var id ID
		err := rows.Scan(&id)
		living[id] = true
		return err
	}); err != nil {
		return err
	}
	if err := eachRow(e.ctx, e.tx, `SELECT i.id,coalesce(b.page,'') FROM items i LEFT JOIN blocks b ON b.id=i.id WHERE i.alive=0 AND i.deleted_seq='0'`, func(rows *sql.Rows) error {
		var id, row ID
		if err := rows.Scan(&id, &row); err != nil {
			return err
		}
		if row.Kind() != RowKind || living[row] {
			return fmt.Errorf("%s has no deletion stamp", id)
		}
		return nil
	}); err != nil {
		return err
	}
	blocks := map[ID]treeNode{}
	rows, err = e.tx.QueryContext(e.ctx, `SELECT b.id,b.page,b.parent,json_extract(i.data,'$.content.kind') FROM blocks b JOIN items i ON i.id=b.id WHERE i.alive=1`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id, page ID
		var parent *ID
		var kind ContentKind
		if err := rows.Scan(&id, &page, &parent, &kind); err != nil {
			return errors.Join(err, rows.Close())
		}
		if page.Kind() == RowKind && kind == InlineDatabase {
			return errors.Join(databaseInRow(), rows.Close())
		}
		blocks[id] = treeNode{parent: parent, page: page, holds: kind.HoldsChildren()}
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	for id, node := range blocks {
		if _, ok := nodes[node.page]; !ok && !living[node.page] {
			return invalidStructure()
		}
		page := node.page
		seen := map[ID]bool{id: true}
		depth := 1
		for node.parent != nil {
			p := *node.parent
			if seen[p] {
				return invalidStructure()
			}
			seen[p] = true
			var ok bool
			node, ok = blocks[p]
			if !ok || !node.holds || node.page != page {
				return invalidStructure()
			}
			depth++
			if depth > MaxBlockDepth {
				return invalidStructure()
			}
		}
	}
	return nil
}

func (e *edit) validateDatabases() error {
	databases, err := e.records(`SELECT id FROM items WHERE kind='database' AND alive=1 ORDER BY id`)
	if err != nil {
		return err
	}
	for _, record := range databases {
		database := record.Item.Data.(Database)
		owner, err := loadRecord(e.ctx, e.tx, database.Block)
		if err != nil {
			return err
		}
		block, ok := owner.Item.Data.(Block)
		if !ok || !owner.Alive || block.Content.Kind != InlineDatabase || block.Content.Database != record.Item.ID() {
			return invalidStructure()
		}
		properties, err := e.dbMembers(record.Item.ID(), PropertyKind)
		if err != nil {
			return err
		}
		defs := map[ID]PropertyDef{}
		options := map[ID]map[ID]bool{}
		title := ID("")
		for _, property := range properties {
			data := property.Item.Data.(Property)
			defs[property.Item.ID()] = data.Definition
			if data.Definition.Type == TitleType {
				if title != "" {
					return invalidStructure()
				}
				title = property.Item.ID()
			}
			options[property.Item.ID()] = map[ID]bool{}
			for _, id := range data.OptionOrder {
				option, err := loadRecord(e.ctx, e.tx, id)
				if err != nil {
					return err
				}
				if !option.Alive || option.Item.Data.(Option).Property != property.Item.ID() {
					return invalidStructure()
				}
				options[property.Item.ID()][id] = true
			}
		}
		if title == "" || len(database.PropertyOrder) != len(properties) || database.PropertyOrder[0] != title {
			return invalidStructure()
		}
		for _, id := range database.PropertyOrder {
			if _, ok := defs[id]; !ok {
				return invalidStructure()
			}
		}
		views, err := e.dbMembers(record.Item.ID(), ViewKind)
		if err != nil {
			return err
		}
		if len(views) == 0 || len(views) != len(database.ViewOrder) {
			return invalidStructure()
		}
		for _, view := range views {
			if !slices.Contains(database.ViewOrder, view.Item.ID()) {
				return invalidStructure()
			}
			wire, err := view.Item.Data.(View).Definition.Wire(func(id ID) (Ref, error) { return Ref{ID: id, Inc: 1}, nil })
			if err != nil {
				return err
			}
			if err := wire.ValidateSchema(defs); err != nil {
				return invalidStructure()
			}
			if err := validateFilterOptions(wire.Filter, defs, options); err != nil {
				return err
			}
		}
		rows, err := e.dbRows(record.Item.ID())
		if err != nil {
			return err
		}
		for _, row := range rows {
			for property, cell := range row.Item.Data.(Row).Cells {
				definition, ok := defs[property]
				if !ok || definition.Type != cell.Type {
					return invalidStructure()
				}
				switch value := cell.Value.(type) {
				case ID:
					if !options[property][value] {
						return invalidStructure()
					}
				case []ID:
					for _, id := range value {
						if !options[property][id] {
							return invalidStructure()
						}
					}
				}
			}
		}
	}
	return nil
}

// validateFilterOptions requires that the conditions, also those in groups,
// name only options of their property. The form of a value tells what it names.
func validateFilterOptions(filters []Filter, defs map[ID]PropertyDef, options map[ID]map[ID]bool) error {
	for _, filter := range filters {
		if parts := slices.Concat(filter.Any, filter.All); len(parts) > 0 {
			if err := validateFilterOptions(parts, defs, options); err != nil {
				return err
			}
			continue
		}
		property := filter.Property.Ref.ID
		if typ := defs[property].Type; len(filter.Value) == 0 || typ != SelectType && typ != MultiSelectType {
			continue
		}
		value := string(filter.Value)
		if !strings.HasPrefix(value, "[") {
			value = "[" + value + "]"
		}
		var targets []Target
		if err := json.Unmarshal([]byte(value), &targets); err != nil {
			return err
		}
		for _, target := range targets {
			if !options[property][target.Ref.ID] {
				return invalidStructure()
			}
		}
	}
	return nil
}
