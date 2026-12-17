/*
Copyright (c) 2013 Blake Smith <blakesmith0@gmail.com>

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in
all copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN
THE SOFTWARE.
*/
package ar

import (
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
)

var (
	// ErrHeader is returned (wrapped) by Next when a member header is malformed.
	ErrHeader = errors.New("ar: invalid header")

	// ErrBadMagicHeader is returned by NewReader when the archive does not
	// start with the "!<arch>\n" global header.
	ErrBadMagicHeader = errors.New("ar: bad magic header")
)

// headerTerminator ends every member header.
const headerTerminator = "`\n"

// Provides read access to an ar archive.
// Call next to skip files
//
// Example:
//
//	reader, err := NewReader(f)
//	if err != nil {
//		return err
//	}
//	var buf bytes.Buffer
//	for {
//		_, err := reader.Next()
//		if err == io.EOF {
//			break
//		}
//		if err != nil {
//			t.Error(err)
//		}
//		io.Copy(&buf, reader)
//	}
type Reader struct {
	r   io.Reader
	nb  int64
	pad int64
}

// NewReader returns a Reader for r after reading the "!<arch>\n" global
// header from it. It returns ErrBadMagicHeader if r does not start with one,
// including when r is empty.
func NewReader(r io.Reader) (*Reader, error) {
	magic := make([]byte, len(GLOBAL_HEADER))
	if _, err := io.ReadFull(r, magic); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return nil, ErrBadMagicHeader
		}
		return nil, err
	}
	if string(magic) != GLOBAL_HEADER {
		return nil, ErrBadMagicHeader
	}

	return &Reader{r: r}, nil
}

func (rd *Reader) string(b []byte) string {
	return strings.TrimRight(string(b), " ")
}

// parseInt parses a space-padded header field. An all-blank field is 0: GNU ar
// leaves fields blank in its long-name table ("//") member.
func (rd *Reader) parseInt(field string, b []byte, base int) (int64, error) {
	s := strings.TrimRight(string(b), " ")
	if s == "" {
		return 0, nil
	}
	n, err := strconv.ParseInt(s, base, 64)
	if err != nil {
		return 0, fmt.Errorf("%w: %s field %q is not a valid number", ErrHeader, field, s)
	}

	return n, nil
}

// parseIntField is parseInt for the base-10 fields stored in an int (uid and
// gid). strconv.Atoi parses straight into an int, so there is no narrowing
// conversion.
func (rd *Reader) parseIntField(field string, b []byte) (int, error) {
	s := strings.TrimRight(string(b), " ")
	if s == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0, fmt.Errorf("%w: %s field %q is not a valid number", ErrHeader, field, s)
	}

	return n, nil
}

// skipUnread moves past the rest of the current member and its padding byte.
// It returns io.ErrUnexpectedEOF if the source ends before the member's data
// does. A missing padding byte at the very end is tolerated.
func (rd *Reader) skipUnread() error {
	nb, pad := rd.nb, rd.pad
	rd.nb, rd.pad = 0, 0
	if nb == 0 && pad == 0 {
		return nil
	}

	if seeker, ok := rd.r.(io.Seeker); ok {
		return skipSeek(seeker, nb, pad)
	}

	if _, err := io.CopyN(io.Discard, rd.r, nb); err != nil {
		if errors.Is(err, io.EOF) {
			return io.ErrUnexpectedEOF
		}
		return err
	}
	if _, err := io.CopyN(io.Discard, rd.r, pad); err != nil && !errors.Is(err, io.EOF) {
		return err
	}

	return nil
}

// skipSeek seeks past nb bytes of data and pad bytes of padding. Seeking past
// the end of a file succeeds silently, so it checks the size first.
func skipSeek(seeker io.Seeker, nb, pad int64) error {
	cur, err := seeker.Seek(0, io.SeekCurrent)
	if err != nil {
		return err
	}
	end, err := seeker.Seek(0, io.SeekEnd)
	if err != nil {
		// the source cannot report its size: skip without the check
		_, err = seeker.Seek(cur+nb+pad, io.SeekStart)
		return err
	}
	target := cur + nb
	if target > end {
		_, _ = seeker.Seek(end, io.SeekStart)
		return io.ErrUnexpectedEOF
	}
	_, err = seeker.Seek(min(target+pad, end), io.SeekStart)

	return err
}

func (rd *Reader) readHeader() (*Header, error) {
	headerBuf := make([]byte, HEADER_BYTE_SIZE)
	if _, err := io.ReadFull(rd.r, headerBuf); err != nil {
		return nil, err
	}

	header := new(Header)
	s := slicer(headerBuf)

	header.Name = rd.string(s.next(16))

	modTime, err := rd.parseInt("modification time", s.next(12), 10)
	if err != nil {
		return nil, err
	}
	header.ModTime = time.Unix(modTime, 0)

	header.Uid, err = rd.parseIntField("uid", s.next(6))
	if err != nil {
		return nil, err
	}

	header.Gid, err = rd.parseIntField("gid", s.next(6))
	if err != nil {
		return nil, err
	}

	// The mode field holds the full st_mode in octal ("100644" for a regular
	// file), but some tools write only the permission bits ("644", or "0" in
	// ELF static libraries). Header.Mode holds the permission bits only, which
	// is what Writer expects (it writes "100" + the octal Mode).
	mode, err := rd.parseInt("mode", s.next(8), 8)
	if err != nil {
		return nil, err
	}
	header.Mode = mode & 0o777

	size, err := rd.parseInt("size", s.next(10), 10)
	if err != nil {
		return nil, err
	}
	if size < 0 {
		return nil, fmt.Errorf("%w: negative size %d", ErrHeader, size)
	}
	header.Size = size

	if terminator := string(s.next(2)); terminator != headerTerminator {
		return nil, fmt.Errorf("%w: header terminator is %q, expected %q", ErrHeader, terminator, headerTerminator)
	}

	rd.nb = header.Size
	rd.pad = header.Size % 2

	return header, nil
}

// Call Next() to skip to the next file in the archive file.
// Returns a Header which contains the metadata about the
// file in the archive.
func (rd *Reader) Next() (*Header, error) {
	err := rd.skipUnread()
	if err != nil {
		return nil, err
	}

	return rd.readHeader()
}

// Read reads from the current member of the archive. It returns io.EOF at the
// end of the member, and io.ErrUnexpectedEOF if the archive ends first.
func (rd *Reader) Read(b []byte) (n int, err error) {
	if rd.nb == 0 {
		return 0, io.EOF
	}
	if int64(len(b)) > rd.nb {
		b = b[0:rd.nb]
	}
	n, err = rd.r.Read(b)
	rd.nb -= int64(n)
	if errors.Is(err, io.EOF) && rd.nb > 0 {
		err = io.ErrUnexpectedEOF
	}

	return n, err
}
