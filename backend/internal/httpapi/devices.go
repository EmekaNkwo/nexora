package httpapi

import (
	"cmp"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/EmekaNkwo/nexora/backend/internal/device"
	"github.com/EmekaNkwo/nexora/backend/internal/store"
	"github.com/EmekaNkwo/nexora/backend/pkg/protocol"
)

const (
	defaultLimit = 50
	maxLimit     = 200
)

type listQuery struct {
	status, typ, region, origin, q string
	sortField                      string
	desc                           bool
	limit                          int
	cursor                         *cursor
}

// cursor is the decoded form of the opaque pagination token: the sort it was issued under,
// plus the sort key and id of the last item on the previous page.
type cursor struct {
	Sort string `json:"s"`
	Key  string `json:"k"`
	ID   string `json:"i"`
}

func encodeCursor(c cursor) string {
	b, _ := json.Marshal(c) // fixed struct of strings cannot fail to marshal
	return base64.RawURLEncoding.EncodeToString(b)
}

func decodeCursor(s string) (cursor, error) {
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return cursor{}, errors.New("malformed")
	}
	var c cursor
	if err := json.Unmarshal(b, &c); err != nil || c.Sort == "" || c.ID == "" {
		return cursor{}, errors.New("malformed")
	}
	return c, nil
}

var sortFields = map[string]bool{"id": true, "name": true, "status": true, "lastSeen": true}

func parseListQuery(r *http.Request) (listQuery, string, string) {
	qs := r.URL.Query()
	lq := listQuery{
		status: qs.Get("status"), typ: qs.Get("type"), region: qs.Get("region"), q: strings.ToLower(qs.Get("q")),
		sortField: "id", limit: defaultLimit,
	}
	if o := qs.Get("origin"); o != "" {
		if o != store.OriginSelf && o != store.OriginAPI {
			return lq, "origin", "must be one of self, api"
		}
		lq.origin = o
	}
	sortParam := "id"
	if s := qs.Get("sort"); s != "" {
		sortParam = s
		field := strings.TrimPrefix(s, "-")
		if !sortFields[field] {
			return lq, "sort", "must be one of id, name, status, lastSeen (optionally prefixed with -)"
		}
		lq.sortField, lq.desc = field, strings.HasPrefix(s, "-")
	}
	if s := qs.Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > maxLimit {
			return lq, "limit", fmt.Sprintf("must be an integer between 1 and %d", maxLimit)
		}
		lq.limit = n
	}
	if s := qs.Get("cursor"); s != "" {
		c, err := decodeCursor(s)
		if err != nil {
			return lq, "cursor", err.Error()
		}
		if c.Sort != sortParam {
			return lq, "cursor", "was issued for a different sort"
		}
		if lq.sortField == "lastSeen" {
			if _, err := strconv.ParseInt(c.Key, 10, 64); err != nil {
				return lq, "cursor", "malformed"
			}
		}
		lq.cursor = &c
	}
	return lq, "", ""
}

func (lq listQuery) matches(v device.View) bool {
	if lq.status != "" && v.Status != lq.status {
		return false
	}
	if lq.origin != "" && v.Origin != lq.origin {
		return false
	}
	if lq.typ != "" && v.Type != lq.typ {
		return false
	}
	if lq.region != "" && v.Location.Region != lq.region {
		return false
	}
	if lq.q != "" {
		hay := strings.ToLower(v.ID + "\x00" + v.Name + "\x00" + v.Location.Site)
		if !strings.Contains(hay, lq.q) {
			return false
		}
	}
	return true
}

func sortKey(v device.View, field string) string {
	switch field {
	case "name":
		return v.Name
	case "status":
		return v.Status
	case "lastSeen":
		return strconv.FormatInt(v.LastSeen, 10)
	default:
		return v.ID
	}
}

// compareViews orders two devices by field ascending, with id as the tiebreaker.
func compareViews(a, b device.View, field string) int {
	var c int
	switch field {
	case "lastSeen":
		c = cmp.Compare(a.LastSeen, b.LastSeen)
	case "name":
		c = cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	case "status":
		c = cmp.Compare(a.Status, b.Status)
	}
	if c != 0 {
		return c
	}
	return cmp.Compare(a.ID, b.ID)
}

// stub returns the stub view that represents the cursor position in sort order.
func (c cursor) stub(field string) device.View {
	v := device.View{ID: c.ID}
	switch field {
	case "name":
		v.Name = c.Key
	case "status":
		v.Status = c.Key
	case "lastSeen":
		v.LastSeen, _ = strconv.ParseInt(c.Key, 10, 64) // validated in parseListQuery
	}
	return v
}

func (a *api) listDevices(w http.ResponseWriter, r *http.Request) {
	lq, param, why := parseListQuery(r)
	if param != "" {
		invalidParam(w, param, why)
		return
	}
	all := a.Devices.List()
	items := make([]device.View, 0, len(all))
	for _, v := range all {
		if lq.matches(v) {
			items = append(items, v)
		}
	}
	slices.SortFunc(items, func(x, y device.View) int {
		c := compareViews(x, y, lq.sortField)
		if lq.desc {
			return -c
		}
		return c
	})
	total := len(items)
	if lq.cursor != nil {
		stub := lq.cursor.stub(lq.sortField)
		start := slices.IndexFunc(items, func(v device.View) bool {
			c := compareViews(v, stub, lq.sortField)
			if lq.desc {
				c = -c
			}
			return c > 0
		})
		if start < 0 {
			start = len(items)
		}
		items = items[start:]
	}
	meta := map[string]any{"total": total, "nextCursor": nil}
	if len(items) > lq.limit {
		items = items[:lq.limit]
		last := items[len(items)-1]
		meta["nextCursor"] = encodeCursor(cursor{Sort: sortParamOf(lq), Key: sortKey(last, lq.sortField), ID: last.ID})
	}
	respondOK(w, items, meta)
}

func sortParamOf(lq listQuery) string {
	if lq.desc {
		return "-" + lq.sortField
	}
	return lq.sortField
}

// deviceFromPath validates the {id} path value and loads the device, writing the error response on failure.
func (a *api) deviceFromPath(w http.ResponseWriter, r *http.Request) (device.View, bool) {
	id := r.PathValue("id")
	if !protocol.ValidDeviceID(id) {
		invalidParam(w, "id", "not a valid device id")
		return device.View{}, false
	}
	v, ok := a.Devices.Get(id)
	if !ok {
		notFound(w, "device")
		return device.View{}, false
	}
	return v, true
}

func (a *api) getDevice(w http.ResponseWriter, r *http.Request) {
	if v, ok := a.deviceFromPath(w, r); ok {
		respondOK(w, v, nil)
	}
}
