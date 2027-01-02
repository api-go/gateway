package gateway

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/api-go/cast"
	"github.com/api-go/file"
)

const maxDeploymentFiles = 100000
const maxDeploymentVersionSize = 8 << 30

type deploymentFile struct {
	Path       string
	Digest     string
	Size       int64
	Executable bool
}

type deploymentVersion struct {
	App         string
	Tag         string
	Base        string
	Chunks      []string
	Files       []deploymentFile
	FullArchive bool
}

func deploymentNameValid(value string) bool {
	if value == "" || len(value) > 128 || strings.HasPrefix(value, ".") {
		return false
	}
	for _, c := range value {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("._-", c)) {
			return false
		}
	}
	return true
}

func deploymentFilePathValid(name string) bool {
	return name != "." && fs.ValidPath(name) && !strings.ContainsAny(name, "\\\x00")
}

func (v deploymentVersion) validate() error {
	if !deploymentNameValid(v.App) || !deploymentNameValid(v.Tag) ||
		(v.Base != "" && (!deploymentNameValid(v.Base) || v.Base == v.Tag)) ||
		(!v.FullArchive && len(v.Files) == 0) || len(v.Files) > maxDeploymentFiles ||
		(v.FullArchive && (v.Base != "" || len(v.Files) != 0 || len(v.Chunks) == 0)) ||
		len(v.Chunks) > maxDeploymentVersionSize/deploymentChunkSize {
		return errors.New("invalid deployment version")
	}
	for _, chunk := range v.Chunks {
		if !deploymentDigestValid(chunk) {
			return errors.New("invalid deployment chunk")
		}
	}
	seen := make(map[string]bool, len(v.Files))
	var size int64
	for _, f := range v.Files {
		if !deploymentFilePathValid(f.Path) || !deploymentDigestValid(f.Digest) ||
			seen[f.Path] || f.Size < 0 || f.Size > maxDeploymentVersionSize-size {
			return errors.New("invalid deployment file manifest")
		}
		size += f.Size
		seen[f.Path] = true
	}
	return nil
}

func (m *Manager) deploymentVersionDir(app, tag string) string {
	return filepath.Join(m.config.DataDir, "deployment", "versions", app, tag)
}

func (m *Manager) assembleDeploymentVersion(v deploymentVersion) error {
	m.artifactMu.RLock()
	defer m.artifactMu.RUnlock()
	if err := v.validate(); err != nil {
		return err
	}
	target := m.deploymentVersionDir(v.App, v.Tag)
	if err := file.Mkdir(filepath.Dir(target)); err != nil {
		return err
	}
	work, err := os.MkdirTemp(filepath.Dir(target), ".gateway-version-*")
	if err != nil {
		return err
	}
	defer file.Remove(work)
	entries, closeArchive, err := m.deploymentArchive(work, v.Chunks)
	if err != nil {
		return err
	}
	defer closeArchive()
	if v.FullArchive {
		v.Files, err = deploymentArchiveManifest(entries)
		if err != nil {
			return err
		}
	}
	tree := filepath.Join(work, "tree")
	for _, entry := range v.Files {
		fromArchive := entries[entry.Path]
		var source io.ReadCloser
		var modified time.Time
		if fromArchive != nil {
			modified = fromArchive.Modified
			source, err = fromArchive.Open()
			delete(entries, entry.Path)
		} else if v.Base != "" {
			baseFile, openErr := file.Open(filepath.Join(m.deploymentVersionDir(v.App, v.Base), filepath.FromSlash(entry.Path)))
			if openErr != nil {
				return openErr
			}
			info, statErr := baseFile.Stat()
			if statErr != nil {
				_ = baseFile.Close()
				return statErr
			}
			modified = info.ModTime()
			source = baseFile
		} else {
			return errors.New("deployment file is missing")
		}
		if err != nil {
			return err
		}
		path := filepath.Join(tree, filepath.FromSlash(entry.Path))
		err = writeDeploymentFile(path, source, entry)
		closeErr := source.Close()
		if err != nil {
			return err
		}
		if closeErr != nil {
			return closeErr
		}
		if !modified.IsZero() {
			if err := os.Chtimes(path, modified, modified); err != nil {
				return err
			}
		}
	}
	if len(entries) != 0 {
		return errors.New("archive includes files outside the deployment manifest")
	}
	if err := file.Move(tree, target); err != nil {
		return err
	}
	if v.FullArchive {
		v.Files = nil
		raw, e := cast.ToJSONBytes(v)
		if e != nil {
			return e
		}
		dir := m.packageDir()
		if e = file.Mkdir(dir); e != nil {
			return e
		}
		sum := sha256.Sum256([]byte(v.App + "/" + v.Tag + ":" + strings.Join(v.Chunks, ":")))
		tmp := filepath.Join(work, "manifest")
		if e = file.WriteBytes(tmp, raw); e != nil {
			return e
		}
		return file.Move(tmp, filepath.Join(dir, hex.EncodeToString(sum[:])))
	}
	return nil
}

func (m *Manager) deploymentArchive(work string, chunks []string) (map[string]*zip.File, func(), error) {
	entries := make(map[string]*zip.File)
	if len(chunks) == 0 {
		return entries, func() {}, nil
	}
	name := filepath.Join(work, "changes.zip")
	output, err := file.Create(name)
	if err != nil {
		return nil, nil, err
	}
	for i, digest := range chunks {
		err = m.appendDeploymentChunk(output, digest, i == len(chunks)-1)
		if err != nil {
			_ = output.Close()
			return nil, nil, err
		}
	}
	if err := output.Close(); err != nil {
		return nil, nil, err
	}
	archive, err := zip.OpenReader(name)
	if err != nil {
		return nil, nil, err
	}
	for _, entry := range archive.File {
		archivePath := strings.TrimSuffix(entry.Name, "/")
		if !deploymentFilePathValid(archivePath) || path.Clean(archivePath) != archivePath {
			_ = archive.Close()
			return nil, nil, errors.New("invalid deployment archive path")
		}
		if entry.FileInfo().IsDir() {
			continue
		}
		if !entry.Mode().IsRegular() || entries[archivePath] != nil || len(entries) >= maxDeploymentFiles {
			_ = archive.Close()
			return nil, nil, errors.New("invalid deployment archive entry")
		}
		entries[archivePath] = entry
	}
	return entries, func() { _ = archive.Close() }, nil
}

func deploymentArchiveManifest(entries map[string]*zip.File) ([]deploymentFile, error) {
	if len(entries) == 0 {
		return nil, errors.New("deployment archive is empty")
	}
	var total uint64
	files := make([]deploymentFile, 0, len(entries))
	for name, entry := range entries {
		size := entry.UncompressedSize64
		if size > maxDeploymentVersionSize-total {
			return nil, errors.New("deployment archive exceeds the uncompressed size limit")
		}
		source, err := entry.Open()
		if err != nil {
			return nil, err
		}
		hash := sha256.New()
		copied, err := io.Copy(hash, io.LimitReader(source, int64(size)+1))
		closeErr := source.Close()
		if err != nil || closeErr != nil || copied != int64(size) {
			return nil, errors.New("cannot read deployment archive file")
		}
		files = append(files, deploymentFile{Path: name, Digest: hex.EncodeToString(hash.Sum(nil)),
			Size: int64(size), Executable: entry.Mode().Perm()&0111 != 0})
		total += size
	}
	return files, nil
}

func (m *Manager) appendDeploymentChunk(output io.Writer, digest string, last bool) error {
	part, err := file.Open(m.deploymentChunkPath(digest))
	if err != nil {
		return err
	}
	defer part.Close()
	hash := sha256.New()
	size, err := io.Copy(io.MultiWriter(output, hash), io.LimitReader(part, deploymentChunkSize+1))
	if err != nil {
		return err
	}
	if size == 0 || size > deploymentChunkSize || (!last && size != deploymentChunkSize) ||
		hex.EncodeToString(hash.Sum(nil)) != digest {
		return errDeploymentChunk
	}
	return nil
}

func writeDeploymentFile(name string, source io.Reader, entry deploymentFile) error {
	output, err := file.Create(name)
	if err != nil {
		return err
	}
	defer output.Close()
	hash := sha256.New()
	size, err := io.Copy(io.MultiWriter(output, hash), io.LimitReader(source, entry.Size+1))
	if err != nil {
		return err
	}
	if size != entry.Size || hex.EncodeToString(hash.Sum(nil)) != entry.Digest {
		return errors.New("deployment file checksum mismatch")
	}
	mode := fs.FileMode(0644)
	if entry.Executable {
		mode = 0755
	}
	if err := output.Chmod(mode); err != nil {
		return err
	}
	return output.Close()
}

func (m *Manager) handleDeploymentVersion(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet && r.URL.Path == "/api/deployment/versions" {
		if r.URL.Query().Get("packages") == "1" {
			list := []deploymentVersion{}
			entries, err := file.ReadDir(m.packageDir())
			if err != nil && !os.IsNotExist(err) {
				http.Error(w, "catalog unavailable", 500)
				return
			}
			for _, entry := range entries {
				b, e := file.ReadBytes(filepath.Join(m.packageDir(), entry.Name))
				if e != nil {
					continue
				}
				v, e := cast.FromJSON[deploymentVersion](b)
				if e == nil && v.FullArchive && v.validate() == nil {
					list = append(list, v)
				}
			}
			writeJSON(w, 200, map[string]any{"packages": list})
			return
		}
		m.handleDeploymentVersionStatus(w, r)
		return
	}
	if r.Method != http.MethodPut {
		w.Header().Set("Allow", http.MethodPut)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 32<<20))
	if err != nil {
		http.Error(w, "invalid deployment manifest", http.StatusBadRequest)
		return
	}
	version, err := cast.FromJSON[deploymentVersion](raw)
	if err != nil {
		http.Error(w, "invalid deployment manifest", http.StatusBadRequest)
		return
	}
	if err := version.validate(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if r.URL.Path == "/api/deployment/versions/diff" {
		missing, err := m.deploymentMissingFiles(version)
		if err != nil {
			http.Error(w, "deployment baseline unavailable", http.StatusConflict)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"base": version.Base, "missing": missing})
		return
	}
	if m.rd != nil {
		if err := m.queueDeploymentVersion(version); err != nil {
			http.Error(w, "deployment version could not be queued", http.StatusConflict)
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"app": version.App, "tag": version.Tag})
		return
	}
	if err := m.assembleDeploymentVersion(version); err != nil {
		http.Error(w, "deployment assembly failed", http.StatusConflict)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"tag": version.Tag, "replicas": deploymentReplicaCount(1)})
}

func (m *Manager) deploymentMissingFiles(v deploymentVersion) ([]string, error) {
	missing := make([]string, 0)
	var base string
	if v.Base != "" {
		base = m.deploymentVersionDir(v.App, v.Base)
		dir, err := file.Open(base)
		if err != nil {
			return nil, err
		}
		if err := dir.Close(); err != nil {
			return nil, err
		}
	}
	for _, entry := range v.Files {
		if base == "" {
			missing = append(missing, entry.Path)
			continue
		}
		same, err := deploymentFileMatches(filepath.Join(base, filepath.FromSlash(entry.Path)), entry)
		if err != nil {
			return nil, err
		}
		if !same {
			missing = append(missing, entry.Path)
		}
	}
	return missing, nil
}

func deploymentFileMatches(name string, entry deploymentFile) (bool, error) {
	f, err := file.Open(name)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() || info.Size() != entry.Size {
		return false, nil
	}
	hash := sha256.New()
	size, err := io.Copy(hash, io.LimitReader(f, entry.Size+1))
	return size == entry.Size && hex.EncodeToString(hash.Sum(nil)) == entry.Digest, err
}

func (m *Manager) handleDeploymentVersionStatus(w http.ResponseWriter, r *http.Request) {
	app, tag := r.URL.Query().Get("app"), r.URL.Query().Get("tag")
	if !deploymentNameValid(app) || !deploymentNameValid(tag) {
		http.Error(w, "invalid deployment version", http.StatusBadRequest)
		return
	}
	replicas, required := 0, 1
	if m.rd == nil {
		dir, err := file.Open(m.deploymentVersionDir(app, tag))
		if err != nil {
			http.NotFound(w, r)
			return
		}
		_ = dir.Close()
		replicas = 1
	} else {
		id := app + "/" + tag
		threshold := m.rd.Do("GET", m.deploymentRedisKey("required:"+id))
		ready := m.rd.Do("SCARD", m.deploymentRedisKey("ready:"+id))
		if threshold.Error != nil || ready.Error != nil {
			http.Error(w, "deployment state unavailable", http.StatusServiceUnavailable)
			return
		}
		required, replicas = threshold.Int(), ready.Int()
		if required == 0 {
			http.NotFound(w, r)
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"replicas": replicas, "required": required, "ready": replicas >= required})
}

func (m *Manager) packageDir() string {
	return filepath.Join(m.config.DataDir, "deployment", "packages")
}
