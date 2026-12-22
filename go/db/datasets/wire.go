package datasets

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"time"
)

// toWire renders the values JSON has no syntax for as the text Postgres's input functions parse
// (the Python SDK's _to_wire): the statement's placeholder cast (e.g. CAST($1 AS timestamptz))
// gives the type.
//
//   - time.Time      -> ISO 8601 with a numeric offset ("2026-11-20T18:06:12.123456+00:00")
//   - time.Duration  -> an interval ("0 days 90 seconds 0 microseconds")
//   - []byte         -> bytea hex ("\\x6869")
//
// Everything else travels as its JSON value. Pass jsonb values as a JSON string (what
// SQLAlchemy's JSON bind processor sends), e.g. string(json.Marshal(v)).
func toWire(v any) any {
	switch x := v.(type) {
	case time.Time:
		return isoformat(x)
	case *time.Time:
		if x == nil {
			return nil
		}
		return isoformat(*x)
	case time.Duration:
		return interval(x)
	case []byte:
		return `\x` + hex.EncodeToString(x)
	case json.RawMessage:
		return x
	default:
		return v
	}
}

// isoformat matches Python's datetime.isoformat() for an aware datetime: microseconds only when
// non-zero (always six digits), and a +HH:MM offset (never "Z").
func isoformat(t time.Time) string {
	layout := "2006-01-02T15:04:05"
	if t.Nanosecond()/1000 != 0 {
		layout += ".000000"
	}
	return t.Format(layout + "-07:00")
}

// interval matches the Python SDK's timedelta rendering: days, seconds, microseconds normalised
// like timedelta (days may be negative, the rest never is).
func interval(d time.Duration) string {
	micros := d.Microseconds()
	const day = int64(86400 * 1e6)
	days := int64(math.Floor(float64(micros) / float64(day)))
	rest := micros - days*day
	return fmt.Sprintf("%d days %d seconds %d microseconds", days, rest/1_000_000, rest%1_000_000)
}

// DecodeRows decodes rows into dst (a pointer to a slice of structs, or anything
// encoding/json accepts) through JSON, so struct tags name the columns.
func DecodeRows(rows []Row, dst any) error {
	data, err := json.Marshal(rows)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, dst)
}
