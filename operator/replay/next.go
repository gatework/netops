package replay

// Each continuation preserves its filters and any fixed batch. A
// projection can remove a link if a caller lacks the downstream permission.
type link struct {
	action string
	args   object
}
type continuation interface{ links(q query) []link }

func (r currentResult) links(q query) []link {
	if r.NextOffset == 0 {
		return nil
	}
	args := object{"limit": q.Limit, "offset": r.NextOffset, "revision": r.Revision}
	if q.DeviceKey != "" {
		args["device_key"] = q.DeviceKey
	}
	if len(q.Dimension) > 0 {
		args["dimension"] = q.Dimension
	}
	return []link{{"current", args}}
}

func (b batches) links(q query) []link {
	var next []link
	if len(b.Collections) == 1 {
		next = append(next, link{"members", object{"collection_id": b.Collections[0].ID}})
	}
	if b.NextBefore != "" {
		next = append(next, link{"collections", object{"before": b.NextBefore, "limit": q.Limit}})
	}
	return next
}

func (m members) links(q query) []link {
	var next []link
	if len(m.Members) == 1 && !m.Members[0].IdentityConflict() {
		next = append(next, link{"model", object{"collection_id": m.CollectionID, "device_key": m.Members[0].Key}})
	}
	if m.NextOffset > 0 {
		next = append(next, link{"members", object{"collection_id": m.CollectionID, "offset": m.NextOffset, "limit": q.Limit}})
	}
	return next
}

func (m modelResult[T]) links(query) []link {
	return m.continueWith("model")
}

func (m rebuilt[T]) links(query) []link {
	return m.continueWith("reproject")
}

func (m modelResult[T]) continueWith(action string) []link {
	if m.NextOffset == 0 {
		return nil
	}
	return []link{{action, object{"collection_id": m.CollectionID, "device_key": m.DeviceKey, "table": m.Table, "offset": m.NextOffset, "limit": m.Limit}}}
}

func (p publication) links(query) []link {
	if p.CollectionID == "" {
		return nil
	}
	return []link{{"members", object{"collection_id": p.CollectionID}}}
}
