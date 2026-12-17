# Golang ar (archive) file reader

This is a simple library for reading and writing [ar](http://en.wikipedia.org/wiki/Ar_(Unix)) files in common format. It is influenced heavily in style and interface from the golang [tar](http://golang.org/pkg/archive/tar/) package.

```go
import "github.com/anchore/ar"
```

## About this fork

This is a maintained fork of [blakesmith/ar](https://github.com/blakesmith/ar), which is no longer actively maintained.

### Migrating from blakesmith/ar

1. Change the import path from `github.com/blakesmith/ar` to `github.com/anchore/ar`.
2. `NewReader` now checks the `!<arch>\n` global header and returns an error:

   ```go
   reader, err := ar.NewReader(f)
   if err != nil {
       return err // ar.ErrBadMagicHeader if f is not an ar archive
   }
   ```

3. `Reader.Next` returns an error wrapping `ar.ErrHeader` for a malformed member header (blakesmith/ar panicked or read the field as 0), and `Next` and `Reader.Read` return `io.ErrUnexpectedEOF` for a truncated archive (blakesmith/ar returned `io.EOF`).

## Author

Written by Blake Smith <blakesmith0@gmail.com>

Licensed under the MIT license (see [LICENSE](LICENSE)).
