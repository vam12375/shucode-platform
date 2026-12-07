package contracts

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// ConversationShareDigest mirrors canonicalizeConversationShareJson in the publisher.
// Object member order is UTF-16 code-unit order. Strings preserve literal HTML and U+2028/U+2029.
func ConversationShareDigest(raw json.RawMessage) (string, error) {
	if !validShareUnicode(raw) {
		return "", errors.New("invalid JSON Unicode")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	canonical, err := canonicalShareValue(dec, 0)
	if err != nil {
		return "", err
	}
	if _, err := dec.Token(); err != io.EOF {
		return "", errors.New("trailing JSON")
	}
	sum := sha256.Sum256([]byte(canonical))
	return hex.EncodeToString(sum[:]), nil
}

func validShareUnicode(raw []byte) bool {
	if !utf8.Valid(raw) {
		return false
	}
	// encoding/json replaces lone surrogates with U+FFFD; the TypeScript publisher rejects them.
	for i := 0; i < len(raw); i++ {
		if raw[i] != '\\' {
			continue
		}
		i++
		if i >= len(raw) || raw[i] != 'u' {
			continue
		}
		if i+4 >= len(raw) {
			return false
		}
		n, err := strconv.ParseUint(string(raw[i+1:i+5]), 16, 16)
		if err != nil {
			return false
		}
		i += 4
		if n < 0xd800 || n > 0xdfff {
			continue
		}
		if n >= 0xdc00 || i+6 >= len(raw) || raw[i+1] != '\\' || raw[i+2] != 'u' {
			return false
		}
		low, err := strconv.ParseUint(string(raw[i+3:i+7]), 16, 16)
		if err != nil || low < 0xdc00 || low > 0xdfff {
			return false
		}
		i += 6
	}
	return true
}

func quoteShareString(value string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range value {
		switch r {
		case '"', '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if r < 0x20 {
				fmt.Fprintf(&b, `\u%04x`, r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}
func canonicalShareValue(d *json.Decoder, depth int) (string, error) {
	if depth > 128 {
		return "", errors.New("excessive JSON nesting")
	}
	token, err := d.Token()
	if err != nil {
		return "", err
	}
	switch v := token.(type) {
	case string:
		return quoteShareString(v), nil
	case float64:
		if v == 0 {
			return "0", nil
		}
	case json.Delim:
		if v != '[' && v != '{' {
			return "", errors.New("unexpected closing delimiter")
		}
		type field struct {
			order []uint16
			text  string
		}
		var members []field
		seen := make(map[string]bool)
		for d.More() {
			var entry field
			if v == '{' {
				kt, err := d.Token()
				if err != nil {
					return "", err
				}
				k, ok := kt.(string)
				if !ok || seen[k] {
					return "", errors.New("invalid or duplicate member")
				}
				seen[k] = true
				entry.order = utf16.Encode([]rune(k))
				entry.text = quoteShareString(k) + ":"
			}
			val, err := canonicalShareValue(d, depth+1)
			if err != nil {
				return "", err
			}
			entry.text += val
			members = append(members, entry)
		}
		end, err := d.Token()
		if err != nil {
			return "", err
		}
		if v == '{' {
			sort.Slice(members, func(i, j int) bool { return slices.Compare(members[i].order, members[j].order) < 0 })
		}
		var b strings.Builder
		b.WriteRune(rune(v))
		for i, m := range members {
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteString(m.text)
		}
		b.WriteRune(rune(end.(json.Delim)))
		return b.String(), nil
	}
	data, err := json.Marshal(token)
	return string(data), err
}
