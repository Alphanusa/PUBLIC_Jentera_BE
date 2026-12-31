package server

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"path"
	"strings"
	"unicode"

	"github.com/google/uuid"

	"github.com/alphanusa/public_jentera_be/core"
)

// defaultProjectFolder is where AI puts its work unless a person chose another folder.
const defaultProjectFolder = "~/projects"

var errProjectFolder = core.NewError(http.StatusBadRequest, "bad_project_folder", "Isi path lengkap ke folder khusus, seperti /srv/projects atau ~/projects. Folder home dan folder yang memuatnya tidak bisa dipakai")

var errHomeUnknown = core.Conflict("folder_not_made", "Jentera belum tahu folder home di server ini. Tes koneksinya dulu, atau pakai path lengkap")

// projectFolder is the full path of the folder that holds the work of AI. It starts with
// "~" while Jentera does not know the home folder, before the first connection.
func projectFolder(row *Record) string {
	folder := cmp.Or(row.ProjectFolder, defaultProjectFolder)
	below, ok := strings.CutPrefix(folder, "~/")
	if home := homeOf(row); ok && home != "" {
		return path.Join(home, below)
	}
	return folder
}

func homeOf(row *Record) string {
	var r Readiness
	if len(row.Readiness) == 0 || json.Unmarshal(row.Readiness, &r) != nil {
		return ""
	}
	return r.Home
}

// ProjectFolder returns the full path of the folder on a server that holds the work of AI.
func (s *Service) ProjectFolder(ctx context.Context, id uuid.UUID) (string, error) {
	row, err := s.repo.Find(ctx, id)
	if err != nil {
		return "", err
	}
	return projectFolder(row), nil
}

// setProjectFolder puts what a person typed into row. Empty means the default.
func setProjectFolder(row *Record, folder string) error {
	folder = strings.TrimSpace(folder)
	if below, ok := strings.CutPrefix(folder, "~"); ok && (below == "" || below[0] == '/') {
		folder = "~" + path.Clean("/"+below)
	} else if folder != "" {
		folder = path.Clean(folder)
	}
	if strings.ContainsFunc(folder, unicode.IsControl) || folder != "" && folder[0] != '/' && !strings.HasPrefix(folder, "~/") {
		return errProjectFolder
	}
	row.ProjectFolder = folder
	// A connection may be limited to this folder, so it must not hold the logins at home.
	if full := strings.TrimSuffix(projectFolder(row), "/") + "/"; full == "/" || full == "~/" || strings.HasPrefix(homeOf(row)+"/", full) {
		return errProjectFolder
	}
	return nil
}

// MakeFolder makes the folder at the full path p on a connected server, with those above
// it that are missing.
func (s *Service) MakeFolder(ctx context.Context, id uuid.UUID, p string) error {
	conn, err := s.Dial(ctx, id)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	if !strings.HasPrefix(p, "/") {
		return errHomeUnknown
	}
	script := `mkdir -p -- "$JENTERA_FOLDER"`
	if conn.Platform == PlatformWindows {
		script, p = `$ErrorActionPreference = 'Stop'; $null = [IO.Directory]::CreateDirectory($env:JENTERA_FOLDER)`, strings.TrimPrefix(p, "/")
	}
	var problem bytes.Buffer
	code, err := conn.Exec(ctx, ExecInput{Script: script, Env: map[string]string{"JENTERA_FOLDER": p}}, io.Discard, &problem)
	if err != nil {
		return err
	}
	if code != 0 {
		slog.Info("Making a folder failed", "server_id", id, "folder", p, "error", clip(problem.String(), 500))
		return core.Conflict("folder_not_made", "Folder "+p+" tidak bisa dibuat di server ini. Cek izin foldernya dan sisa disknya, atau pakai folder lain")
	}
	return nil
}
