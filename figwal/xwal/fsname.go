package xwal

import (
	"runtime"
	"strings"
)

const fsReserved = `<>:"|?*%`

var fsEncode = runtime.GOOS == "windows"

func fsName(key string) string {
	if !fsEncode || !strings.ContainsAny(key, fsReserved) {
		return key
	}
	var b strings.Builder
	b.Grow(len(key) + 8)
	for i := 0; i < len(key); i++ {
		if c := key[i]; strings.IndexByte(fsReserved, c) >= 0 {
			const hex = "0123456789ABCDEF"
			b.WriteByte('%')
			b.WriteByte(hex[c>>4])
			b.WriteByte(hex[c&0xF])
		} else {
			b.WriteByte(key[i])
		}
	}
	return b.String()
}

func fsNames(keys []string) []string {
	out := make([]string, len(keys))
	for i, k := range keys {
		out[i] = fsName(k)
	}
	return out
}

func keyName(name string) string {
	if !fsEncode || !strings.Contains(name, "%") {
		return name
	}
	var b strings.Builder
	b.Grow(len(name))
	for i := 0; i < len(name); i++ {
		if name[i] == '%' && i+2 < len(name) {
			if hi, lo := unhex(name[i+1]), unhex(name[i+2]); hi >= 0 && lo >= 0 {
				b.WriteByte(byte(hi<<4 | lo))
				i += 2
				continue
			}
		}
		b.WriteByte(name[i])
	}
	return b.String()
}

func unhex(c byte) int {
	switch {
	case c >= '0' && c <= '9':
		return int(c - '0')
	case c >= 'A' && c <= 'F':
		return int(c-'A') + 10
	}
	return -1
}
