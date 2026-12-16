package zip

import (
	"archive/zip"
	"compress/flate"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// Create a Zip file `{repository}.zip` and recursively add the contents of all paths in the `tozip` array to it.
// Deletes the original contents of `repository` such that only the newly created Zip file remains.
func Zip(repository string, tozip []string) error {
	file, err := os.Create(fmt.Sprintf("%s.zip", repository))
	if err != nil {
		return err
	}
	defer file.Close()

	w := zip.NewWriter(file)
	w.RegisterCompressor(zip.Deflate, func(out io.Writer) (io.WriteCloser, error) {
		return flate.NewWriter(out, flate.BestCompression)
	})
	defer w.Close()

	parentDir := filepath.Dir(repository)

	walker := func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		abspath, err := filepath.Rel(parentDir, path)
		if err != nil {
			return err
		}
		abspath = filepath.ToSlash(abspath)
		if info.IsDir() {
			// Packed refs can leave refs/ empty, but Git still requires the
			// directory to recognize an extracted bare repository.
			_, err := w.Create(abspath + "/")
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			// Store the link itself, like git archive, instead of reading its target.
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			header, err := zip.FileInfoHeader(info)
			if err != nil {
				return err
			}
			header.Name = abspath
			header.Method = zip.Deflate
			f, err := w.CreateHeader(header)
			if err != nil {
				return err
			}
			_, err = io.WriteString(f, target)
			return err
		}

		file, err := os.Open(path)
		if err != nil {
			return err
		}
		defer file.Close()

		f, err := w.Create(abspath)
		if err != nil {
			return err
		}

		_, err = io.Copy(f, file)
		if err != nil {
			return err
		}

		return nil
	}

	for _, path := range tozip {
		err = filepath.Walk(path, walker)
		if err != nil {
			return err
		}
	}

	// The writer buffers its output and writes the central directory on Close,
	// so the archive is only complete once both closes succeed.
	if err := w.Close(); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}

	for _, dir := range tozip {
		err = os.RemoveAll(dir)
		if err != nil {
			return err
		}
	}
	return nil
}
