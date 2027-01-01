package notebook

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"slices"
)

// A row holds a list of blocks like a page, its body. The blocks have the same
// operations, versions and undo as those of a page.
//
// A body that comes or goes with its row is one thing, because the rows of one
// database can hold hundreds of thousands of blocks. Statements set all its
// blocks dead or alive without loading them. A block that went with its row
// has no deletion stamp, so the store itself says what the row brings back.
// After each step this holds: such a block has a dead row, and a dead row has
// no living block.

// rowHasText is true for a row r with a block that is not an empty paragraph.
const rowHasText = `EXISTS(SELECT 1 FROM blocks m JOIN items mi ON mi.id=m.id WHERE m.page=r.id AND mi.alive=1
	AND NOT (json_extract(mi.data,'$.content.kind')='paragraph' AND coalesce(json_array_length(mi.data,'$.content.text'),0)=0))`

// goneWithRow selects the blocks that went with their row, one of a list.
const goneWithRow = `alive=0 AND deleted_seq='0' AND id IN (SELECT id FROM blocks WHERE page IN (SELECT value FROM json_each(?)))`

// rowsWithText returns those of the rows that have text.
func rowsWithText(ctx context.Context, q dbReader, rows []ID) (map[ID]bool, error) {
	list, err := idList(rows)
	if err != nil {
		return nil, err
	}
	ids, err := queryIDs(ctx, q, `SELECT r.id FROM rows r WHERE r.id IN (SELECT value FROM json_each(?)) AND `+rowHasText, list)
	if err != nil {
		return nil, err
	}
	return idSet(ids), nil
}

// rowBodies warns that the Markdown of a table leaves out the text that the
// rows hold.
func rowBodies(database ID, count int) Warning {
	return Warning{Code: "row_bodies", Path: string(database), Message: fmt.Sprintf("Rows with text of their own: %d. The table does not show it. Read the database to find the rows with \"body\": true, and read each of them with the row selector.", count)}
}

func idSet(ids []ID) map[ID]bool {
	set := make(map[ID]bool, len(ids))
	for _, id := range ids {
		set[id] = true
	}
	return set
}

// rowHome names the database and the page of a row, also of a deleted one.
func rowHome(ctx context.Context, q dbReader, row ID) (database, page ID, err error) {
	err = q.QueryRowContext(ctx, `SELECT r.database_id,b.page FROM rows r JOIN databases d ON d.id=r.database_id JOIN blocks b ON b.id=d.block WHERE r.id=?`, row).Scan(&database, &page)
	return database, page, err
}

// bodyBuckets names the content files of a body. A long body is spread over 16
// files, so that a small change does not write all of it again.
func bodyBuckets(row ID) []string {
	buckets := make([]string, 16)
	first := sha256.Sum256([]byte(row))
	for i := range buckets {
		buckets[i] = hex.EncodeToString([]byte{first[0] + byte(i)})
	}
	return buckets
}

func bodyBucket(row, block ID) string {
	first, hash := sha256.Sum256([]byte(row)), sha256.Sum256([]byte(block))
	return hex.EncodeToString([]byte{first[0] + hash[0]&15})
}

// bodies returns the living blocks of rows.
func (e *edit) bodies(rows []ID) ([]itemRecord, error) {
	list, err := idList(rows)
	if err != nil {
		return nil, err
	}
	return e.records(`SELECT b.id FROM blocks b JOIN items i ON i.id=b.id WHERE b.page IN (SELECT value FROM json_each(?)) AND i.alive=1 ORDER BY b.page,b.parent,b.position,b.id`, list)
}

// bumpBody raises the versions of a row whose body changed, and of its
// database and its page, as a changed cell does. The row and the database are
// no effects of the edit: they did not change for a reader, and a table reads
// its rows again for each of them.
func (e *edit) bumpBody(row ID) error {
	var database ID
	var aggregate string
	err := e.tx.QueryRowContext(e.ctx, `SELECT r.database_id,i.aggregate_version FROM rows r JOIN items i ON i.id=r.id WHERE r.id=? AND i.alive=1`, row).Scan(&database, &aggregate)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := e.dbTrackLineage(database); err != nil {
		return err
	}
	if aggregate == sequenceString(e.seq) {
		return nil
	}
	if _, err := e.tx.ExecContext(e.ctx, `UPDATE items SET aggregate_version=? WHERE id=?`, sequenceString(e.seq), row); err != nil {
		return err
	}
	_, err = e.dbRaise(database)
	return err
}

// noteMarks remembers whether the rows that hold a block had text before the
// action writes the block.
func (e *edit) noteMarks(states ...*itemRecord) error {
	for _, state := range states {
		if state == nil || !state.inBody() {
			continue
		}
		row := state.Item.Data.(Block).Page
		if _, ok := e.marks[row]; ok {
			continue
		}
		marked, err := rowsWithText(e.ctx, e.tx, []ID{row})
		if err != nil {
			return err
		}
		if e.marks == nil {
			e.marks = map[ID]bool{}
		}
		e.marks[row] = marked[row]
	}
	return nil
}

// showMarks makes each row whose mark changed an effect of the action.
func (e *edit) showMarks() error {
	rows := slices.Sorted(maps.Keys(e.marks))
	marked, err := rowsWithText(e.ctx, e.tx, rows)
	if err != nil {
		return err
	}
	rows = slices.DeleteFunc(rows, func(row ID) bool { return e.marks[row] == marked[row] })
	records, err := loadRecords(e.ctx, e.tx, rows)
	if err != nil {
		return err
	}
	for _, record := range records {
		if record.Alive {
			e.noteEffect(record)
		}
	}
	return nil
}

// dropBodies deletes the bodies of rows that go. A block that this unit
// changed before gets a stamp and a part in the undo of its own, because the
// undo has to give it back as it was before the unit.
func (e *edit) dropBodies(rows []ID) error {
	if len(rows) == 0 {
		return nil
	}
	going := idSet(rows)
	goes := func(record itemRecord) bool {
		return record.Alive && record.inBody() && going[record.Item.Data.(Block).Page]
	}
	for _, id := range slices.Sorted(maps.Keys(e.changes)) {
		if !goes(e.changes[id].After) {
			continue
		}
		record, err := loadRecord(e.ctx, e.tx, id)
		if err != nil {
			return err
		}
		record.Alive, record.DeletedAt = false, e.seq
		if err := e.write(record); err != nil {
			return err
		}
	}
	list, err := idList(rows)
	if err != nil {
		return err
	}
	err = eachRow(e.ctx, e.tx, `SELECT b.page,sum(length(CAST(i.data AS BLOB))+128) FROM blocks b JOIN items i ON i.id=b.id WHERE b.page IN (SELECT value FROM json_each(?)) AND i.alive=1 GROUP BY b.page`, func(rows *sql.Rows) error {
		var row ID
		var size int64
		if err := rows.Scan(&row, &size); err != nil {
			return err
		}
		if e.dropped == nil {
			e.dropped = map[ID]int64{}
		}
		e.dropped[row] = size
		return nil
	}, list)
	if err != nil {
		return err
	}
	if _, err := e.tx.ExecContext(e.ctx, `UPDATE items SET alive=0 WHERE alive=1 AND id IN (SELECT id FROM blocks WHERE page IN (SELECT value FROM json_each(?)))`, list); err != nil {
		return err
	}
	for id, record := range e.effects {
		if goes(record) {
			record.Alive = false
			e.effects[id] = record
		}
	}
	return nil
}

// reviveBodies brings back what went with the rows. Like every item that an
// undo brings back, the blocks get a new incarnation and no older versions, so
// an edit that was prepared before does not apply to them. They keep their
// places, because nothing could have been put beside them.
func (e *edit) reviveBodies(rows []ID) error {
	if len(rows) == 0 {
		return nil
	}
	list, err := idList(rows)
	if err != nil {
		return err
	}
	if err := e.noteReturn(rows, list); err != nil {
		return err
	}
	seq := sequenceString(e.seq)
	if _, err := e.tx.ExecContext(e.ctx, `UPDATE created SET inc=? WHERE session=? AND id IN (SELECT id FROM items WHERE `+goneWithRow+`)`, seq, e.session, list); err != nil {
		return err
	}
	if _, err := e.tx.ExecContext(e.ctx, `DELETE FROM group_versions WHERE item_id IN (SELECT id FROM items WHERE `+goneWithRow+`)`, list); err != nil {
		return err
	}
	_, err = e.tx.ExecContext(e.ctx, `UPDATE items SET alive=1,inc=?,own_version=?,aggregate_version=? WHERE `+goneWithRow, seq, seq, seq, list)
	return err
}

// stampLeftBehind gives the blocks that went with a row an ordinary deletion
// stamp, if the row lives again without them. A page recovery writes a row and
// the body that a revision has, and nothing else may come back later.
func (e *edit) stampLeftBehind(changed []itemStep) error {
	var came []ID
	for _, step := range changed {
		if step.id.Kind() == RowKind && step.before == nil {
			came = append(came, step.id)
		}
	}
	if len(came) == 0 {
		return nil
	}
	list, err := idList(came)
	if err != nil {
		return err
	}
	_, err = e.tx.ExecContext(e.ctx, `UPDATE items SET deleted_seq=? WHERE `+goneWithRow, sequenceString(e.seq), list)
	return err
}

// noteBodyFiles notes the files of the bodies that came or went with rows.
func (e *edit) noteBodyFiles(rows []ID) error {
	list, err := idList(rows)
	if err != nil {
		return err
	}
	rows, err = queryIDs(e.ctx, e.tx, `SELECT value FROM json_each(?) WHERE EXISTS(SELECT 1 FROM blocks WHERE page=value)`, list)
	if err != nil {
		return err
	}
	for _, row := range rows {
		folder, err := e.bodyFolder(row)
		if err != nil {
			return err
		}
		if folder == "" {
			continue
		}
		for _, bucket := range bodyBuckets(row) {
			e.files[folder+bucket+".json"] = true
		}
	}
	return nil
}

// bodyFolder is the folder of the bodies that a row's one is in.
func (e *edit) bodyFolder(row ID) (string, error) {
	database, page, err := rowHome(e.ctx, e.tx, row)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return databaseFolder(page, database) + "bodies/", err
}

func recordIDs(records []itemRecord) []ID {
	ids := make([]ID, len(records))
	for i, record := range records {
		ids[i] = record.Item.ID()
	}
	return ids
}

// newBodies lists, for each row that came with these changes, the blocks that
// came with it. Nobody can have changed them since, so they need no parts.
func (e *edit) newBodies(changes map[ID]itemChange) (map[ID][]ID, error) {
	var came []ID
	for id, change := range changes {
		if id.Kind() == RowKind && change.After.Alive && (change.Before == nil || !change.Before.Alive) {
			came = append(came, id)
		}
	}
	if len(came) == 0 {
		return nil, nil
	}
	list, err := idList(came)
	if err != nil {
		return nil, err
	}
	bodies := map[ID][]ID{}
	err = eachRow(e.ctx, e.tx, `SELECT b.page,b.id FROM blocks b JOIN items i ON i.id=b.id WHERE b.page IN (SELECT value FROM json_each(?)) AND i.alive=1 AND i.inc=? ORDER BY b.id`, func(rows *sql.Rows) error {
		var row, block ID
		if err := rows.Scan(&row, &block); err != nil {
			return err
		}
		change, written := e.changes[block]
		if _, own := changes[block]; written && !own || change.Before != nil && change.Before.Alive {
			return nil // it has a part: in another component, or because it was elsewhere before
		}
		bodies[row] = append(bodies[row], block)
		return nil
	}, list, sequenceString(e.seq))
	return bodies, err
}

// bodyGuard says why the undo of a row that came must not delete its body: the
// body is no longer what came with the row. Blocks with a part have a guard of
// their own.
func (e *edit) bodyGuard(part undoPart, named map[ID]bool) (string, error) {
	inc := sequenceString(Sequence(part.incarnation()))
	listed := idSet(part.Body)
	reason := ""
	err := eachRow(e.ctx, e.tx, `SELECT b.id,i.inc=?,i.own_version=? FROM blocks b JOIN items i ON i.id=b.id WHERE b.page=? AND i.alive=1`, func(rows *sql.Rows) error {
		var id ID
		var same, unchanged bool
		if err := rows.Scan(&id, &same, &unchanged); err != nil {
			return err
		}
		switch {
		case listed[id] && !same:
			reason = "missing"
		case listed[id] && !unchanged, !listed[id] && !named[id]:
			reason = "later"
		}
		delete(listed, id)
		return nil
	}, inc, inc, part.Written.Item.ID())
	if err != nil || reason != "" || len(listed) == 0 {
		return reason, err
	}
	// The rest was deleted, or moved to another place.
	list, err := idList(slices.Collect(maps.Keys(listed)))
	if err != nil {
		return "", err
	}
	var moved int
	if err := e.tx.QueryRowContext(e.ctx, `SELECT count(*) FROM items WHERE id IN (SELECT value FROM json_each(?)) AND alive=1 AND inc=?`, list, inc).Scan(&moved); err != nil {
		return "", err
	}
	if moved == len(listed) {
		return "later", nil
	}
	return "missing", nil
}

// bodyReturn is what an undo has to know of the blocks that come back with
// their rows, before they get their new incarnation.
type bodyReturn struct {
	named     map[ID]itemRecord // blocks that the undo entries of the person name
	unchanged map[ID]bool       // blocks that nobody had written since their row came
}

// noteReturn looks only at blocks that entries name or list, because a body can
// be large.
func (e *edit) noteReturn(rows []ID, list string) error {
	e.returned = bodyReturn{unchanged: map[ID]bool{}}
	if e.entries == nil {
		return nil
	}
	among, err := idList(slices.Collect(maps.Keys(e.entries.blocks)))
	if err != nil {
		return err
	}
	ids, err := queryIDs(e.ctx, e.tx, `SELECT value FROM json_each(?) WHERE value IN (SELECT id FROM items WHERE `+goneWithRow+`)`, among, list)
	if err != nil {
		return err
	}
	if e.returned.named, err = loadRecords(e.ctx, e.tx, ids); err != nil {
		return err
	}
	for _, row := range rows {
		for incarnation := range e.entries.lists[row] {
			ids, err := queryIDs(e.ctx, e.tx, `SELECT b.id FROM blocks b JOIN items i ON i.id=b.id WHERE b.page=? AND i.alive=0 AND i.deleted_seq='0' AND i.inc=? AND i.own_version=i.inc`, row, sequenceString(Sequence(incarnation)))
			if err != nil {
				return err
			}
			for _, id := range ids {
				e.returned.unchanged[id] = true
			}
		}
	}
	return nil
}

// movePageIntoRow appends the blocks of a page to the body of a row and deletes
// the page. Undo takes back all of it or nothing.
func (e *edit) movePageIntoRow(op *MovePageIntoRowOp) error {
	page, err := e.resolve(op.Page, PageKind)
	if err != nil {
		return err
	}
	row, err := e.resolve(op.Row, RowKind)
	if err != nil {
		return err
	}
	id := page.Item.ID()
	subpages, err := e.siblings(PageKind, "", &id, nil)
	if err != nil {
		return err
	}
	if len(subpages) > 0 {
		return &editFailure{Status: "refused", Reason: "has_subpages"}
	}
	blocks, err := e.records(`SELECT b.id FROM blocks b JOIN items i ON i.id=b.id WHERE b.page=? AND i.alive=1 ORDER BY b.position,b.id`, id)
	if err != nil {
		return err
	}
	roots := 0
	for _, record := range blocks {
		block := record.Item.Data.(Block)
		if block.Content.Kind == InlineDatabase {
			return databaseInRow() // it may even be the one with the row
		}
		if block.Parent == nil {
			roots++
		}
	}
	positions, err := e.places(BlockKind, row.Item.ID(), nil, nil, nil, nil, roots)
	if err != nil {
		return err
	}
	previous := e.component
	defer func() { e.component = previous }()
	e.component = id
	for _, record := range blocks {
		block := record.Item.Data.(Block)
		block.Page = row.Item.ID()
		if block.Parent == nil {
			block.Position, positions = positions[0], positions[1:]
		}
		record.Item.Data = block
		if err := e.write(record, PlaceGroup); err != nil {
			return err
		}
	}
	if page, err = loadRecord(e.ctx, e.tx, id); err != nil {
		return err
	}
	return e.deleteSubtrees([]itemRecord{page})
}
