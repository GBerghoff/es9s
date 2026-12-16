package demo

import (
	"fmt"
	"path"
	"sort"
	"strconv"
	"strings"
)

func (s *demoState) resolveTargetIndices(target string) ([]string, bool) {
	t := strings.TrimSpace(target)
	if t == "" || t == "_all" || t == "*" {
		out := make([]string, len(s.indexOrder))
		copy(out, s.indexOrder)
		return out, true
	}

	parts := strings.Split(t, ",")
	seen := map[string]bool{}
	var out []string

	add := func(name string) {
		if name != "" && !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
	}

	for _, part := range parts {
		p := strings.TrimSpace(part)
		if p == "" {
			continue
		}
		if _, ok := s.indices[p]; ok {
			add(p)
			continue
		}
		matchedAlias := false
		for _, a := range s.aliases {
			if a.Alias == p {
				add(a.Index)
				matchedAlias = true
			}
		}
		if matchedAlias {
			continue
		}
		if strings.ContainsAny(p, "*?[") {
			for _, name := range s.indexOrder {
				if ok, _ := path.Match(p, name); ok {
					add(name)
				}
			}
			for _, a := range s.aliases {
				if ok, _ := path.Match(p, a.Alias); ok {
					add(a.Index)
				}
			}
		}
	}

	if len(out) == 0 && !strings.ContainsAny(t, "*?[") && t != "_all" {
		return nil, false
	}
	return out, true
}

func (s *demoState) runSearch(target, luceneQ string, dsl map[string]any, size int, sortExpr string, fields []string) ([]map[string]any, int64, bool) {
	indices, ok := s.resolveTargetIndices(target)
	if !ok {
		return nil, 0, false
	}

	var dslQuery map[string]any
	if dsl != nil {
		if sz, ok := toInt(dsl["size"]); ok && sz >= 0 {
			size = sz
		}
		if qObj, ok := dsl["query"].(map[string]any); ok {
			dslQuery = qObj
		}
		if len(fields) == 0 {
			if srcArr, ok := dsl["_source"].([]any); ok {
				for _, f := range srcArr {
					if str, ok := f.(string); ok {
						fields = append(fields, str)
					}
				}
			}
		}
	}
	if size <= 0 {
		size = 10
	}

	type hitEntry struct {
		index string
		doc   demoDoc
	}
	var matched []hitEntry
	for _, idxName := range indices {
		idx := s.indices[idxName]
		if idx == nil {
			continue
		}
		for _, doc := range idx.Docs {
			if dslQuery != nil {
				if !evalDSLQuery(doc.Source, dslQuery) {
					continue
				}
			} else if strings.TrimSpace(luceneQ) != "" {
				if !evalLuceneQuery(doc.Source, luceneQ) {
					continue
				}
			}
			matched = append(matched, hitEntry{index: idxName, doc: doc})
		}
	}

	if sortExpr != "" {
		sortField, desc := parseSortExpr(sortExpr)
		sort.SliceStable(matched, func(i, j int) bool {
			vi := fmt.Sprint(lookupField(matched[i].doc.Source, sortField))
			vj := fmt.Sprint(lookupField(matched[j].doc.Source, sortField))
			if desc {
				return vi > vj
			}
			return vi < vj
		})
	} else {
		// Default newest timestamp first.
		sort.SliceStable(matched, func(i, j int) bool {
			ti := fmt.Sprint(matched[i].doc.Source["timestamp"])
			tj := fmt.Sprint(matched[j].doc.Source["timestamp"])
			return ti > tj
		})
	}

	total := int64(len(matched))
	if len(matched) > size {
		matched = matched[:size]
	}

	hits := make([]map[string]any, 0, len(matched))
	for _, m := range matched {
		src := projectFields(m.doc.Source, fields)
		hits = append(hits, map[string]any{
			"_index":  m.index,
			"_id":     m.doc.ID,
			"_score":  1.0,
			"_source": src,
		})
	}
	return hits, total, true
}

func projectFields(src map[string]any, fields []string) map[string]any {
	if len(fields) == 0 {
		return cloneMap(src)
	}
	out := make(map[string]any, len(fields))
	for _, f := range fields {
		if val, ok := lookupFieldOK(src, f); ok {
			out[f] = val
		}
	}
	return out
}

func parseSortExpr(expr string) (string, bool) {
	parts := strings.SplitN(strings.TrimSpace(expr), ":", 2)
	field := strings.TrimSpace(parts[0])
	desc := false
	if len(parts) == 2 && strings.EqualFold(strings.TrimSpace(parts[1]), "desc") {
		desc = true
	}
	return field, desc
}

func evalLuceneQuery(src map[string]any, raw string) bool {
	q := strings.TrimSpace(raw)
	if q == "" || q == "*" || q == "*:*" {
		return true
	}
	// Support simple OR clauses split around " OR ", and AND clauses within each.
	orParts := strings.Split(q, " OR ")
	for _, orClause := range orParts {
		andParts := strings.Split(orClause, " AND ")
		allAnd := true
		for _, part := range andParts {
			for _, token := range splitQueryTokens(part) {
				if token == "" || strings.EqualFold(token, "AND") || strings.EqualFold(token, "OR") {
					continue
				}
				if !matchLuceneToken(src, token) {
					allAnd = false
					break
				}
			}
			if !allAnd {
				break
			}
		}
		if allAnd {
			return true
		}
	}
	return false
}

func splitQueryTokens(s string) []string {
	var tokens []string
	var cur strings.Builder
	inQuote := false
	for _, r := range s {
		switch {
		case r == '"':
			inQuote = !inQuote
		case (r == ' ' || r == '\t') && !inQuote:
			if cur.Len() > 0 {
				tokens = append(tokens, cur.String())
				cur.Reset()
			}
		default:
			cur.WriteRune(r)
		}
	}
	if cur.Len() > 0 {
		tokens = append(tokens, cur.String())
	}
	return tokens
}

func matchLuceneToken(src map[string]any, token string) bool {
	if strings.HasPrefix(token, "-") && len(token) > 1 {
		return !matchLuceneToken(src, token[1:])
	}
	if colon := strings.IndexByte(token, ':'); colon > 0 {
		field := strings.TrimSuffix(token[:colon], ".keyword")
		val := strings.Trim(token[colon+1:], `"`)
		return matchFieldValue(src, field, val)
	}
	// Full-text scan across all string fields.
	needle := strings.ToLower(strings.Trim(token, `"`))
	for _, v := range src {
		if strings.Contains(strings.ToLower(fmt.Sprint(v)), needle) {
			return true
		}
	}
	return false
}

func evalDSLQuery(src map[string]any, q map[string]any) bool {
	if _, ok := q["match_all"]; ok {
		return true
	}
	if termMap, ok := q["term"].(map[string]any); ok {
		for k, v := range termMap {
			field := strings.TrimSuffix(k, ".keyword")
			want := extractTermValue(v)
			if !matchFieldValue(src, field, fmt.Sprint(want)) {
				return false
			}
		}
		return true
	}
	if termsMap, ok := q["terms"].(map[string]any); ok {
		for k, arrRaw := range termsMap {
			field := strings.TrimSuffix(k, ".keyword")
			arr, ok := arrRaw.([]any)
			if !ok {
				return false
			}
			matched := false
			for _, item := range arr {
				if matchFieldValue(src, field, fmt.Sprint(item)) {
					matched = true
					break
				}
			}
			if !matched {
				return false
			}
		}
		return true
	}
	if matchMap, ok := q["match"].(map[string]any); ok {
		for k, v := range matchMap {
			field := strings.TrimSuffix(k, ".keyword")
			want := fmt.Sprint(extractTermValue(v))
			got := fmt.Sprint(lookupField(src, field))
			if !strings.Contains(strings.ToLower(got), strings.ToLower(want)) {
				return false
			}
		}
		return true
	}
	if qsMap, ok := q["query_string"].(map[string]any); ok {
		qStr, _ := qsMap["query"].(string)
		return evalLuceneQuery(src, qStr)
	}
	if rangeMap, ok := q["range"].(map[string]any); ok {
		for k, condRaw := range rangeMap {
			cond, ok := condRaw.(map[string]any)
			if !ok {
				return false
			}
			val, found := lookupFieldOK(src, strings.TrimSuffix(k, ".keyword"))
			if !found {
				return false
			}
			if !evalRange(val, cond) {
				return false
			}
		}
		return true
	}
	if boolMap, ok := q["bool"].(map[string]any); ok {
		for _, key := range []string{"must", "filter"} {
			if raw, exists := boolMap[key]; exists {
				for _, clause := range toQuerySlice(raw) {
					if !evalDSLQuery(src, clause) {
						return false
					}
				}
			}
		}
		if raw, exists := boolMap["must_not"]; exists {
			for _, clause := range toQuerySlice(raw) {
				if evalDSLQuery(src, clause) {
					return false
				}
			}
		}
		if raw, exists := boolMap["should"]; exists {
			clauses := toQuerySlice(raw)
			if len(clauses) > 0 {
				anyOK := false
				for _, clause := range clauses {
					if evalDSLQuery(src, clause) {
						anyOK = true
						break
					}
				}
				if !anyOK {
					return false
				}
			}
		}
		return true
	}
	return true
}

func toQuerySlice(v any) []map[string]any {
	switch t := v.(type) {
	case map[string]any:
		return []map[string]any{t}
	case []any:
		out := make([]map[string]any, 0, len(t))
		for _, item := range t {
			if m, ok := item.(map[string]any); ok {
				out = append(out, m)
			}
		}
		return out
	}
	return nil
}

func extractTermValue(v any) any {
	if m, ok := v.(map[string]any); ok {
		if inner, has := m["value"]; has {
			return inner
		}
		if inner, has := m["query"]; has {
			return inner
		}
	}
	return v
}

func matchFieldValue(src map[string]any, field, want string) bool {
	val, ok := lookupFieldOK(src, field)
	if !ok {
		return false
	}
	gotStr := strings.ToLower(fmt.Sprint(val))
	wantStr := strings.ToLower(want)
	if strings.Contains(wantStr, "*") {
		matched, _ := path.Match(wantStr, gotStr)
		return matched
	}
	return gotStr == wantStr || strings.Contains(gotStr, wantStr)
}

func evalRange(val any, cond map[string]any) bool {
	numVal, isNum := toFloat(val)
	valStr := fmt.Sprint(val)
	for op, boundRaw := range cond {
		if isNum {
			if bNum, ok := toFloat(boundRaw); ok {
				switch op {
				case "gt":
					if !(numVal > bNum) {
						return false
					}
				case "gte":
					if !(numVal >= bNum) {
						return false
					}
				case "lt":
					if !(numVal < bNum) {
						return false
					}
				case "lte":
					if !(numVal <= bNum) {
						return false
					}
				}
				continue
			}
		}
		bStr := fmt.Sprint(boundRaw)
		switch op {
		case "gt":
			if !(valStr > bStr) {
				return false
			}
		case "gte":
			if !(valStr >= bStr) {
				return false
			}
		case "lt":
			if !(valStr < bStr) {
				return false
			}
		case "lte":
			if !(valStr <= bStr) {
				return false
			}
		}
	}
	return true
}

func lookupField(src map[string]any, dotPath string) any {
	v, _ := lookupFieldOK(src, dotPath)
	return v
}

func lookupFieldOK(src map[string]any, dotPath string) (any, bool) {
	if v, ok := src[dotPath]; ok {
		return v, true
	}
	parts := strings.Split(dotPath, ".")
	var cur any = src
	for _, p := range parts {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		next, exists := m[p]
		if !exists {
			return nil, false
		}
		cur = next
	}
	return cur, true
}

func toInt(v any) (int, bool) {
	switch t := v.(type) {
	case int:
		return t, true
	case int64:
		return int(t), true
	case float64:
		return int(t), true
	case string:
		n, err := strconv.Atoi(t)
		return n, err == nil
	}
	return 0, false
}

func toFloat(v any) (float64, bool) {
	switch t := v.(type) {
	case int:
		return float64(t), true
	case int64:
		return float64(t), true
	case float64:
		return t, true
	case string:
		f, err := strconv.ParseFloat(t, 64)
		return f, err == nil
	}
	return 0, false
}
