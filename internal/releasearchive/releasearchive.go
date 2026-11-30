// Package releasearchive writes the release .tar.gz archives.
//
// The writer fixes every tar header field (mode, uid, gid, owner names,
// modification time, USTAR format) and reads only file contents, so the
// archives are byte-for-byte reproducible and can never pick up host file
// metadata the way the previous `tar -czf` recipe could on macOS, where bsdtar
// adds AppleDouble `._<name>` entries when a staged file carries extended
// attributes such as `com.apple.provenance`.
package releasearchive

import (
	"archive/tar"
	"compress/gzip"
	"fmt"
	"os"
)

// File describes one entry to write into an archive.
type File struct {
	// Name is the entry name inside the archive, for example "aimebu".
	Name string
	// Source is the path of the file whose contents go into the entry.
	Source string
	// Mode is the entry permission, for example 0o755 for a binary.
	Mode int64
}

// Write creates the gzip-compressed tar archive at dest with exactly one entry
// per file, in the given order. The gzip stream carries no name, comment or
// modification time, so identical inputs produce identical bytes. On any error
// the partial dest file is removed.
func Write(dest string, files []File) (err error) {
	out, err := os.Create(dest)
	if err != nil {
		return err
	}
	defer func() {
		closeErr := out.Close()
		if err == nil {
			err = closeErr
		}
		if err != nil {
			os.Remove(dest)
		}
	}()

	gz := gzip.NewWriter(out)
	tw := tar.NewWriter(gz)
	for _, file := range files {
		if err := writeFile(tw, file); err != nil {
			return err
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return gz.Close()
}

func writeFile(tw *tar.Writer, file File) error {
	data, err := os.ReadFile(file.Source)
	if err != nil {
		return fmt.Errorf("read %s: %w", file.Source, err)
	}
	header := &tar.Header{
		Format:   tar.FormatUSTAR,
		Typeflag: tar.TypeReg,
		Name:     file.Name,
		Mode:     file.Mode,
		Size:     int64(len(data)),
		// Uid, Gid, Uname, Gname and ModTime stay at their zero values:
		// uid and gid 0, empty owner names, and the Unix epoch as mtime.
	}
	if err := tw.WriteHeader(header); err != nil {
		return fmt.Errorf("write header %s: %w", file.Name, err)
	}
	if _, err := tw.Write(data); err != nil {
		return fmt.Errorf("write %s: %w", file.Name, err)
	}
	return nil
}
