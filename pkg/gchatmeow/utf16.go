package gchatmeow

import "unicode/utf16"

// UTF16String is a string in UTF-16 code units, which is what Google Chat
// annotation offsets count.
type UTF16String []uint16

func NewUTF16String(s string) UTF16String {
	return utf16.Encode([]rune(s))
}

func (u UTF16String) String() string {
	return string(utf16.Decode(u))
}
