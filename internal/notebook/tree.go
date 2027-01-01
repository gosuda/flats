package notebook

import (
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
)

func NewID(kind Kind) (ID, error) {
	prefix, ok := kindPrefixes[kind]
	if !ok {
		return "", fmt.Errorf("unknown item kind %q", kind)
	}
	var data [16]byte
	if _, err := rand.Read(data[:]); err != nil {
		return "", err
	}
	return ID(prefix + idEncoding.EncodeToString(data[:])), nil
}

func (e *edit) resolve(target Target, kind Kind) (itemRecord, error) {
	var ref Ref
	if target.Ref != nil {
		ref = *target.Ref
	} else {
		var ok bool
		ref, ok = e.refs[target.Tmp]
		if !ok {
			return itemRecord{}, gone()
		}
	}
	if kind != "" && !kind.allows(ref.ID.Kind()) {
		return itemRecord{}, invalidStructure()
	}
	if ref.Inc == 0 {
		if !e.browser || e.session == "" {
			return itemRecord{}, gone()
		}
		var inc string
		err := e.tx.QueryRowContext(e.ctx, `SELECT inc FROM created WHERE session=? AND id=?`, e.session, ref.ID).Scan(&inc)
		if errors.Is(err, sql.ErrNoRows) {
			return itemRecord{}, gone()
		}
		if err != nil {
			return itemRecord{}, err
		}
		n, err := parseDBDecimal(inc)
		if err != nil {
			return itemRecord{}, err
		}
		ref.Inc = Incarnation(n)
	}
	record, err := loadRecord(e.ctx, e.tx, ref.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return itemRecord{}, gone()
	}
	if err != nil {
		return itemRecord{}, err
	}
	if !record.Alive || record.Item.Ref != ref {
		return itemRecord{}, gone()
	}
	return record, nil
}

func (e *edit) parent(target *Target, kind Kind) (*ID, error) {
	if target == nil {
		return nil, nil
	}
	record, err := e.resolve(*target, kind)
	if err != nil {
		return nil, err
	}
	id := record.Item.ID()
	return &id, nil
}

func (e *edit) newItem(kind Kind, fields CreateFields, data ItemData) (itemRecord, error) {
	var id ID
	if fields.ProposedID != nil {
		id = *fields.ProposedID
	} else {
		var err error
		id, err = NewID(kind)
		if err != nil {
			return itemRecord{}, err
		}
	}
	var count int
	if err := e.tx.QueryRowContext(e.ctx, `SELECT count(*) FROM allocated_ids WHERE id=?`, id).Scan(&count); err != nil {
		return itemRecord{}, err
	}
	if count != 0 {
		return itemRecord{}, &editFailure{Status: "refused", Reason: "allocated_id"}
	}
	record := itemRecord{Item: Item{Ref: Ref{ID: id, Inc: Incarnation(e.seq)}, Ver: Version(e.seq), V: map[GroupKey]Version{}, Data: data}, Alive: true, Aggregate: Version(e.seq)}
	if err := e.write(record); err != nil {
		return itemRecord{}, err
	}
	e.refs[fields.Ref] = record.Item.Ref
	if e.browser {
		if _, err := e.tx.ExecContext(e.ctx, `INSERT INTO created(session,id,inc) VALUES(?,?,?)`, e.session, id, strconv.FormatUint(uint64(e.seq), 10)); err != nil {
			return itemRecord{}, err
		}
	}
	return record, nil
}

// joinComponents makes undo reverse every change so far as a whole or not at all.
func (e *edit) joinComponents() {
	for id, change := range e.changes {
		change.Component = ""
		e.changes[id] = change
	}
}

func (e *edit) write(record itemRecord, groups ...GroupKey) error {
	previous, err := loadRecord(e.ctx, e.tx, record.Item.ID())
	var before *itemRecord
	if err == nil {
		before = &previous
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	record.Item.V = maps.Clone(record.Item.V)
	for _, group := range groups {
		record.Item.V[group] = Version(e.seq)
	}
	record.Item.Ver = max(Version(record.Item.Ref.Inc), record.Aggregate)
	for _, v := range record.Item.V {
		record.Item.Ver = max(record.Item.Ver, v)
	}
	if err := e.noteMarks(before, &record); err != nil {
		return err
	}
	if err := e.put(before, record); err != nil {
		return err
	}
	if e.changes == nil {
		e.changes = map[ID]itemChange{}
	}
	change, ok := e.changes[record.Item.ID()]
	if !ok {
		if before != nil {
			before.Item.Ver = e.versionBefore(before.Item)
			if original, found := e.oldPlaces[record.Item.ID()]; found {
				_, _, position := undoPlace(original)
				switch data := before.Item.Data.(type) {
				case Page:
					data.Position = position
					before.Item.Data = data
				case Block:
					data.Position = position
					before.Item.Data = data
				}
			}
		}
		change.Before = before
	}
	change.After = record
	if change.Component != "" && e.component != "" && change.Component != e.component {
		// A shared write joins the complete inverse components, not just this item.
		for id, related := range e.changes {
			if related.Component == change.Component {
				related.Component = e.component
				e.changes[id] = related
			}
		}
		change.Component = e.component
	} else if change.Component == "" {
		change.Component = e.component
	}
	change.Groups = append(change.Groups, groups...)
	slices.Sort(change.Groups)
	change.Groups = slices.Compact(change.Groups)
	e.changes[record.Item.ID()] = change
	e.noteEffect(record)
	owners := map[ID]bool{}
	if before != nil {
		if b, ok := before.Item.Data.(Block); ok {
			owners[b.Page] = true
		}
	}
	if b, ok := record.Item.Data.(Block); ok {
		owners[b.Page] = true
	}
	for owner := range owners {
		bump := e.bumpPage
		if owner.Kind() == RowKind {
			bump = e.bumpBody
		}
		if err := bump(owner); err != nil {
			return err
		}
	}
	return nil
}

func (e *edit) bumpPage(id ID) error {
	record, err := loadRecord(e.ctx, e.tx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	before := record
	if e.pageBefore == nil {
		e.pageBefore = map[ID]Version{}
	}
	e.pageBefore[id] = e.versionBefore(record.Item)
	record.Aggregate = max(record.Aggregate, Version(e.seq))
	record.Item.Ver = max(record.Item.Ver, record.Aggregate)
	if err := e.put(&before, record); err != nil {
		return err
	}
	e.noteEffect(record)
	return nil
}

func (e *edit) noteEffect(record itemRecord) {
	if e.effects == nil {
		e.effects = map[ID]itemRecord{}
	}
	e.effects[record.Item.ID()] = record
}

func (e *edit) records(query string, args ...any) ([]itemRecord, error) {
	ids, err := queryIDs(e.ctx, e.tx, query, args...)
	if err != nil {
		return nil, err
	}
	stored, err := loadRecords(e.ctx, e.tx, ids)
	if err != nil {
		return nil, err
	}
	records := make([]itemRecord, len(ids))
	for i, id := range ids {
		records[i] = stored[id]
	}
	return records, nil
}

func (e *edit) siblings(kind Kind, page ID, parent *ID, exclude map[ID]bool) ([]itemRecord, error) {
	var list []itemRecord
	var err error
	if kind == PageKind {
		list, err = e.records(`SELECT p.id FROM pages p JOIN items i ON p.id=i.id WHERE i.alive=1 AND p.parent IS ? ORDER BY p.position,p.id`, parent)
	} else {
		list, err = e.records(`SELECT b.id FROM blocks b JOIN items i ON b.id=i.id WHERE i.alive=1 AND b.page=? AND b.parent IS ? ORDER BY b.position,b.id`, page, parent)
	}
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(list, func(r itemRecord) bool { return exclude[r.Item.ID()] }), nil
}

func (e *edit) siblingPlaces(kind Kind, page ID, parent *ID, exclude map[ID]bool) ([]itemRecord, error) {
	query := `SELECT p.id,i.inc,p.position FROM pages p JOIN items i ON i.id=p.id WHERE i.alive=1 AND p.parent IS ? ORDER BY p.position,p.id`
	args := []any{parent}
	if kind == BlockKind {
		// These are the living blocks. Only for a row that went, they are the
		// ones that went with it, whose order its undo needs.
		query = `SELECT b.id,i.inc,b.position FROM blocks b JOIN items i ON i.id=b.id WHERE i.deleted_seq='0' AND b.page=? AND b.parent IS ? ORDER BY b.position,b.id`
		args = []any{page, parent}
	}
	rows, err := e.tx.QueryContext(e.ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []itemRecord
	for rows.Next() {
		var id ID
		var inc, position string
		if err := rows.Scan(&id, &inc, &position); err != nil {
			return nil, err
		}
		if exclude[id] {
			continue
		}
		n, err := parseDBDecimal(inc)
		if err != nil {
			return nil, err
		}
		var data ItemData = Page{Parent: parent, Position: position}
		if kind == BlockKind {
			data = Block{Page: page, Parent: parent, Position: position}
		}
		result = append(result, itemRecord{Item: Item{Ref: Ref{ID: id, Inc: Incarnation(n)}, Data: data}, Alive: true})
	}
	return result, rows.Err()
}

func (e *edit) place(kind Kind, page ID, parent *ID, before, after *Target, exclude map[ID]bool) (string, error) {
	keys, err := e.places(kind, page, parent, before, after, exclude, 1)
	if err != nil {
		return "", err
	}
	return keys[0], nil
}

func (e *edit) places(kind Kind, page ID, parent *ID, before, after *Target, exclude map[ID]bool, count int) ([]string, error) {
	if count == 0 {
		return nil, nil
	}
	siblings, err := e.siblingPlaces(kind, page, parent, exclude)
	if err != nil {
		return nil, err
	}
	anchor := before
	if after != nil {
		anchor = after
	}
	index := len(siblings)
	if anchor != nil {
		r, err := e.resolve(*anchor, kind)
		if err != nil {
			return nil, err
		}
		index = -1
		for i, s := range siblings {
			if s.Item.ID() == r.Item.ID() {
				index = i
				if after != nil {
					index++
				}
				break
			}
		}
		if index < 0 {
			return nil, invalidStructure()
		}
	}
	bounds := func() (string, string) {
		left, right := "", ""
		if index > 0 {
			_, _, left = undoPlace(siblings[index-1].Item)
		}
		if index < len(siblings) {
			_, _, right = undoPlace(siblings[index].Item)
		}
		return left, right
	}
	left, right := bounds()
	positions, err := positionsBetween(left, right, count)
	if err == nil {
		return positions, nil
	}
	keys := rebalancePositions(len(siblings))
	for i, sibling := range siblings {
		record, err := loadRecord(e.ctx, e.tx, sibling.Item.ID())
		if err != nil {
			return nil, err
		}
		if e.oldPlaces == nil {
			e.oldPlaces = map[ID]Item{}
		}
		if _, written := e.changes[record.Item.ID()]; !written {
			if _, ok := e.oldPlaces[record.Item.ID()]; !ok {
				e.oldPlaces[record.Item.ID()] = record.Item
			}
		}
		before := record
		switch data := record.Item.Data.(type) {
		case Page:
			data.Position = keys[i]
			record.Item.Data = data
		case Block:
			data.Position = keys[i]
			record.Item.Data = data
		}
		// A physical rekey is not an assignment to the logical place group.
		if err := e.put(&before, record); err != nil {
			return nil, err
		}
		e.noteEffect(record)
		siblings[i] = record
	}
	left, right = bounds()
	return positionsBetween(left, right, count)
}

func (e *edit) subtree(root itemRecord) ([]itemRecord, error) {
	var result []itemRecord
	if root.Item.Kind() == BlockKind {
		var visit func(itemRecord) error
		visit = func(r itemRecord) error {
			result = append(result, r)
			b := r.Item.Data.(Block)
			children, err := e.siblings(BlockKind, b.Page, idPointer(r.Item.ID()), nil)
			if err != nil {
				return err
			}
			for _, child := range children {
				if err := visit(child); err != nil {
					return err
				}
			}
			return nil
		}
		if err := visit(root); err != nil {
			return nil, err
		}
		return result, nil
	}
	var pages func(itemRecord) error
	pages = func(r itemRecord) error {
		result = append(result, r)
		blocks, err := e.siblings(BlockKind, r.Item.ID(), nil, nil)
		if err != nil {
			return err
		}
		for _, block := range blocks {
			tree, err := e.subtree(block)
			if err != nil {
				return err
			}
			result = append(result, tree...)
		}
		children, err := e.siblings(PageKind, "", idPointer(r.Item.ID()), nil)
		if err != nil {
			return err
		}
		for _, child := range children {
			if err := pages(child); err != nil {
				return err
			}
		}
		return nil
	}
	if err := pages(root); err != nil {
		return nil, err
	}
	return result, nil
}

func idPointer(id ID) *ID { return &id }

func (e *edit) selected(targets []Target, kind Kind) ([]itemRecord, error) {
	byID := map[ID]itemRecord{}
	for _, target := range targets {
		r, err := e.resolve(target, kind)
		if err != nil {
			return nil, err
		}
		byID[r.Item.ID()] = r
	}
	paths := map[ID][]placeStep{}
	var roots []itemRecord
	for id, r := range byID {
		path, nested, err := e.documentPath(r, byID)
		if err != nil {
			return nil, err
		}
		if nested {
			continue
		}
		paths[id] = path
		roots = append(roots, r)
	}
	slices.SortFunc(roots, func(a, b itemRecord) int {
		return slices.CompareFunc(paths[a.Item.ID()], paths[b.Item.ID()], func(a, b placeStep) int {
			// A page's own blocks precede content on its subpages; their position keys are unrelated.
			if a.ID.Kind() != b.ID.Kind() {
				if a.ID.Kind() == BlockKind {
					return -1
				}
				return 1
			}
			if cmp := strings.Compare(a.Position, b.Position); cmp != 0 {
				return cmp
			}
			return strings.Compare(string(a.ID), string(b.ID))
		})
	})
	return roots, nil
}

type placeStep struct {
	Position string
	ID       ID
}

func (e *edit) documentPath(record itemRecord, selected map[ID]itemRecord) ([]placeStep, bool, error) {
	var path []placeStep
	current := record
	for {
		_, parent, position := undoPlace(current.Item)
		path = append(path, placeStep{Position: position, ID: current.Item.ID()})
		if row, ok := current.Item.Data.(Row); ok {
			database, err := loadRecord(e.ctx, e.tx, row.Database)
			if err != nil {
				return nil, false, err
			}
			path[len(path)-1].Position, parent = row.Position, idPointer(database.Item.Data.(Database).Block)
		}
		if parent == nil {
			if current.Item.Kind() == BlockKind {
				page := current.Item.Data.(Block).Page
				var err error
				current, err = loadRecord(e.ctx, e.tx, page)
				if err != nil {
					return nil, false, err
				}
				continue
			}
			break
		}
		if _, nested := selected[*parent]; nested {
			return nil, true, nil
		}
		var err error
		current, err = loadRecord(e.ctx, e.tx, *parent)
		if err != nil {
			return nil, false, err
		}
	}
	slices.Reverse(path)
	return path, false, nil
}

type treeNode struct {
	parent *ID
	page   ID
	holds  bool
}

// checkTree refuses an invalid tree of pages or blocks after a step. The tree
// was valid before it, and the place of a block depends only on the page or
// the row that holds it. So the blocks of the others need no check.
func (e *edit) checkTree(changed []itemStep) error {
	treeChanged := false
	owners := map[ID]bool{}
	for _, step := range changed {
		switch step.id.Kind() {
		case PageKind:
			moved := step.before == nil || step.now == nil
			if moved {
				owners[step.id] = true
			}
			treeChanged = treeChanged || moved || !sameParent(step.before.Item.Data.(Page).Parent, step.now.Item.Data.(Page).Parent)
		case RowKind:
			if step.before == nil || step.now == nil {
				owners[step.id] = true
			}
		case BlockKind:
			for _, state := range step.states() {
				owners[state.Item.Data.(Block).Page] = true
			}
		}
	}
	if treeChanged {
		if err := e.checkPages(); err != nil {
			return err
		}
	}
	if len(owners) == 0 {
		return nil
	}
	return e.checkBlocks(slices.Collect(maps.Keys(owners)))
}

func (e *edit) checkPages() error {
	nodes := map[ID]treeNode{}
	err := eachRow(e.ctx, e.tx, `SELECT p.id,p.parent FROM pages p JOIN items i ON i.id=p.id WHERE i.alive=1`, func(rows *sql.Rows) error {
		var id ID
		var node treeNode
		if err := rows.Scan(&id, &node.parent); err != nil {
			return err
		}
		nodes[id] = node
		return nil
	})
	if err != nil {
		return err
	}
	if len(nodes) == 0 {
		return &editFailure{Status: "refused", Reason: "last_page"}
	}
	for id := range nodes {
		if !validPath(nodes, id, MaxPageDepth, func(treeNode, treeNode) bool { return true }) {
			return invalidStructure()
		}
	}
	return nil
}

// checkBlocks checks every block of the pages and rows, which must be alive if
// they have blocks. A row holds no database.
func (e *edit) checkBlocks(owners []ID) error {
	among, err := idList(owners)
	if err != nil {
		return err
	}
	nodes := map[ID]treeNode{}
	err = eachRow(e.ctx, e.tx, `SELECT b.id,b.page,b.parent,json_extract(i.data,'$.content.kind'),coalesce(p.alive,0) FROM blocks b JOIN items i ON i.id=b.id LEFT JOIN items p ON p.id=b.page WHERE i.alive=1 AND b.page IN (SELECT value FROM json_each(?))`, func(rows *sql.Rows) error {
		var id ID
		var node treeNode
		var kind ContentKind
		var pageAlive bool
		if err := rows.Scan(&id, &node.page, &node.parent, &kind, &pageAlive); err != nil {
			return err
		}
		if !pageAlive {
			return invalidStructure()
		}
		if kind == InlineDatabase && node.page.Kind() == RowKind {
			return databaseInRow()
		}
		node.holds = kind.HoldsChildren()
		nodes[id] = node
		return nil
	}, among)
	if err != nil {
		return err
	}
	for id := range nodes {
		if !validPath(nodes, id, MaxBlockDepth, func(child, parent treeNode) bool { return parent.holds && parent.page == child.page }) {
			return invalidStructure()
		}
	}
	return nil
}

// validPath says whether the parents of a node exist, accept their children,
// form no circle and are not too deep.
func validPath(nodes map[ID]treeNode, id ID, limit int, accepts func(child, parent treeNode) bool) bool {
	node := nodes[id]
	for depth := 1; node.parent != nil; depth++ {
		parent, ok := nodes[*node.parent]
		if !ok || depth == limit || !accepts(node, parent) {
			return false
		}
		node = parent
	}
	return true
}
