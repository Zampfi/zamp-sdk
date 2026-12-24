package datasets

import (
	"database/sql/driver"
	"encoding"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"time"

	sq "github.com/Masterminds/squirrel"
)

// Statement is what Execute, Tx.Add and Stream run: a squirrel statement, or SQL text from S. A
// squirrel statement is written with squirrel's own "?" and is sent with Postgres placeholders ($1,
// $2).
type Statement interface {
	ToSql() (string, []any, error)
}

// Stmt is a statement as SQL text with its positional arguments ($1 = Args[0]), for what squirrel
// has no builder for.
type Stmt struct {
	SQL  string
	Args []any
}

// S makes a statement of SQL text and its arguments, $1 being the first. It is for what squirrel has
// no builder for, such as WITH and UNION:
//
//	rows, err := datasets.Execute(ctx, datasets.S(`SELECT id FROM a UNION SELECT id FROM b WHERE n > $1`, 5))
func S(sql string, args ...any) Stmt { return Stmt{SQL: sql, Args: args} }

// ToSql makes a Stmt a Statement: its text and arguments as they are.
func (st Stmt) ToSql() (string, []any, error) { return st.SQL, st.Args, nil }

var squirrelPackage = reflect.TypeOf(sq.Eq{}).PkgPath()

// render gives a statement's SQL text and arguments. A squirrel statement gets Postgres
// placeholders here, on the outermost statement, so the numbers stay right with subqueries inside
// (squirrel's default "?" is not Postgres). Anything else is taken as it is.
func render(st Statement) (Stmt, error) {
	// A pointer to a statement is the statement (&q for a squirrel q), and a nil one is none.
	if rv := reflect.ValueOf(st); rv.Kind() == reflect.Pointer {
		if rv.IsNil() {
			st = nil
		} else if pointee, ok := rv.Elem().Interface().(Statement); ok {
			st = pointee
		}
	}
	isExpression := false // a squirrel value that takes no placeholder setting, such as sq.Expr
	switch q := st.(type) {
	case nil:
		return Stmt{}, &AgentDbError{Message: "no statement was given", StatementIndex: -1}
	case sq.SelectBuilder:
		st = q.PlaceholderFormat(sq.Dollar)
	case sq.InsertBuilder:
		st = q.PlaceholderFormat(sq.Dollar)
	case sq.UpdateBuilder:
		st = q.PlaceholderFormat(sq.Dollar)
	case sq.DeleteBuilder:
		st = q.PlaceholderFormat(sq.Dollar)
	default:
		isExpression = reflect.TypeOf(st).PkgPath() == squirrelPackage
	}
	sql, args, err := st.ToSql()
	if err == nil && isExpression {
		sql, err = sq.Dollar.ReplacePlaceholders(sql)
	}
	if err != nil {
		return Stmt{}, &AgentDbError{Message: "the statement could not be built: " + err.Error(), StatementIndex: -1, Err: err}
	}
	return Stmt{SQL: sql, Args: args}, nil
}

type wireStmt struct {
	SQL          string `json:"sql"`
	Args         []any  `json:"args,omitempty"`
	ExpectedRows *int   `json:"expected_rows,omitempty"`
}

func toWireStmt(st Statement, expectedRows *int) (wireStmt, error) {
	text, err := render(st)
	if err != nil {
		return wireStmt{}, err
	}
	ws := wireStmt{SQL: text.SQL, ExpectedRows: expectedRows}
	for i, arg := range text.Args {
		w, err := toWire(arg)
		if err != nil {
			return ws, &AgentDbError{Message: fmt.Sprintf("argument $%d %s", i+1, err), StatementIndex: -1}
		}
		ws.Args = append(ws.Args, w)
	}
	return ws, nil
}

// toWire renders the values JSON has no syntax for as the text Postgres's input functions parse: the
// statement's placeholder cast (e.g. CAST($1 AS timestamptz)) gives the type.
//
//   - time.Time      -> ISO 8601 with a numeric offset ("2026-11-20T18:06:12.123456+00:00")
//   - time.Duration  -> an interval ("0 days 90 seconds 0 microseconds")
//   - []byte         -> bytea hex ("\\x6869")
//
// A pointer to one of these (nil is NULL) and a named byte-slice type travel the same way, and a
// value with a database/sql Value method travels as that value.
// Everything else travels as its JSON value. Pass jsonb values as a JSON string, e.g.
// string(json.Marshal(v)).
//
// Inside a list, a map or a struct, bytes and durations have no wire form: JSON would carry base64
// and nanoseconds, which Postgres reads as other values. That is an error.
func toWire(v any) (any, error) {
	switch x := v.(type) {
	case nil:
		return nil, nil
	case time.Time:
		return isoformat(x), nil
	case *time.Time:
		if x == nil {
			return nil, nil
		}
		return isoformat(*x), nil
	case time.Duration:
		return interval(x), nil
	case []byte:
		return `\x` + hex.EncodeToString(x), nil
	case driver.Valuer:
		// A database/sql value (sql.NullString, a UUID, a decimal) is sent as what it hands a
		// database: as JSON, a sql.NullString would be an object.
		if rv := reflect.ValueOf(v); rv.Kind() == reflect.Pointer && rv.IsNil() {
			return nil, nil
		}
		value, err := x.Value()
		if err != nil {
			return nil, fmt.Errorf("has no database value: %w", err)
		}
		return toWire(value)
	case json.Marshaler, encoding.TextMarshaler:
		return v, nil // the type says how it is written (json.RawMessage)
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Pointer:
		if rv.IsNil() {
			return nil, nil
		}
		switch elem := rv.Type().Elem(); elem.Kind() {
		case reflect.Slice, reflect.Array, reflect.Map, reflect.Pointer:
			return toWire(rv.Elem().Interface()) // sent, and checked, as the value it points to
		default:
			if binary(elem) {
				return toWire(rv.Elem().Interface())
			}
		}
	case reflect.Slice:
		if binary(rv.Type()) {
			return `\x` + hex.EncodeToString(rv.Bytes()), nil
		}
	}
	if holdsBinary(rv, map[visit]bool{}) {
		return nil, errors.New("holds a []byte or a time.Duration inside a list, a map or a struct, which has no wire form: pass each as its own argument, or as text with a cast in the SQL")
	}
	return v, nil
}

var (
	durationType      = reflect.TypeOf(time.Duration(0))
	jsonMarshalerType = reflect.TypeOf((*json.Marshaler)(nil)).Elem()
	textMarshalerType = reflect.TypeOf((*encoding.TextMarshaler)(nil)).Elem()
)

// writesItself: a value of type t says how it is written as JSON.
func writesItself(t reflect.Type) bool {
	return t.Implements(jsonMarshalerType) || t.Implements(textMarshalerType)
}

// binary: t is a duration or a byte slice that JSON would write in a form Postgres misreads.
func binary(t reflect.Type) bool {
	return !writesItself(t) && (t == durationType || (t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.Uint8))
}

// visit is a pointer, map or slice that holdsBinary has gone into.
type visit struct {
	typ reflect.Type
	at  uintptr
	len int
}

// holdsBinary looks for a binary value in what JSON writes of rv. It goes into nothing twice, so a
// value that holds itself ends here and is left to the JSON encoder, which reports it.
func holdsBinary(rv reflect.Value, seen map[visit]bool) bool {
	switch rv.Kind() {
	case reflect.Invalid:
		return false // what a nil pointer or interface holds
	case reflect.Pointer, reflect.Map, reflect.Slice:
		v := visit{typ: rv.Type(), at: rv.Pointer()}
		if rv.Kind() == reflect.Slice {
			v.len = rv.Len()
		}
		if seen[v] {
			return false
		}
		seen[v] = true
	}
	// encoding/json also asks the pointer to a value it can take the address of.
	if writesItself(rv.Type()) || rv.CanAddr() && writesItself(reflect.PointerTo(rv.Type())) {
		return false
	}
	if binary(rv.Type()) {
		return true
	}
	switch rv.Kind() {
	case reflect.Interface, reflect.Pointer:
		return holdsBinary(rv.Elem(), seen)
	case reflect.Slice, reflect.Array:
		switch elem := rv.Type().Elem(); elem.Kind() {
		case reflect.Interface, reflect.Pointer, reflect.Slice, reflect.Array, reflect.Map, reflect.Struct:
		default:
			if elem != durationType {
				return false // a list of plain values holds none
			}
		}
		for i := 0; i < rv.Len(); i++ {
			if holdsBinary(rv.Index(i), seen) {
				return true
			}
		}
	case reflect.Map:
		for it := rv.MapRange(); it.Next(); {
			if holdsBinary(it.Value(), seen) {
				return true
			}
		}
	case reflect.Struct:
		for i := 0; i < rv.NumField(); i++ {
			if isWritten(rv.Type().Field(i)) && holdsBinary(rv.Field(i), seen) {
				return true
			}
		}
	}
	return false
}

// isWritten: JSON writes the field, or the exported fields of a struct embedded there.
func isWritten(field reflect.StructField) bool {
	return field.Tag.Get("json") != "-" && (field.IsExported() || field.Anonymous)
}

// isoformat matches Python's datetime.isoformat() for an aware datetime: microseconds only when
// non-zero (always six digits), and a +HH:MM offset (never "Z"), with its seconds when it has any
// (an old local-time zone): cut to minutes, the value would name another instant.
func isoformat(t time.Time) string {
	layout := "2006-01-02T15:04:05"
	if t.Nanosecond()/1000 != 0 {
		layout += ".000000"
	}
	if _, offset := t.Zone(); offset%60 != 0 {
		return t.Format(layout + "-07:00:00")
	}
	return t.Format(layout + "-07:00")
}

// interval matches the Python SDK's timedelta rendering: days, seconds, microseconds normalised
// like timedelta (days may be negative, the rest never is).
func interval(d time.Duration) string {
	micros := d.Microseconds()
	const day = int64(86400 * 1e6)
	days, rest := micros/day, micros%day
	if rest < 0 { // Python's timedelta keeps seconds and microseconds positive
		days, rest = days-1, rest+day
	}
	return fmt.Sprintf("%d days %d seconds %d microseconds", days, rest/1_000_000, rest%1_000_000)
}
