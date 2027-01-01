package ai

import (
	"cmp"
	"context"
	"path"
	"strings"
	"sync"

	"github.com/google/uuid"
	"github.com/pkg/sftp"

	"github.com/alphanusa/public_jentera_be/core/server"
)

// Skill is a guide of a person (package skill) for one run.
type Skill struct {
	Name   string // of its folder too, so only a-z, 0-9, and -
	About  string
	Needs  string
	Always bool // the agent reads it before it starts, and not only when it needs it
	Files  []SkillFile
}

// SkillFile is a file of a skill. The guide itself is SKILL.md.
type SkillFile struct {
	Path string // in the folder of the skill, with slashes
	Data []byte
	Run  bool // it is a program
}

// skillsAt is the folder of the skills of a run.
func (p program) skillsAt(home string, run uuid.UUID) string {
	return strings.Join([]string{home, ".jentera", "runs", run.String(), "skills"}, p.slash())
}

func (p program) slash() string {
	if p.platform == server.PlatformWindows {
		return `\`
	}
	return "/"
}

// skillGuide tells an agent which skills it has and where they are. Their text stays out of
// its context until it reads it. Both programs can read a file, so they need no other way to
// get one, and the settings of the person stay as they are.
func (p program) skillGuide(dir string, skills []Skill) string {
	first, later, files := "", "", false
	for _, skill := range skills {
		line := "- " + skill.Name + ": " + skill.About
		if skill.Needs != "" {
			line += " Needs: " + skill.Needs
		}
		line += " File: " + strings.Join([]string{dir, skill.Name, "SKILL.md"}, p.slash()) + "\n"
		if skill.Always {
			first += line
		} else {
			later += line
		}
		files = files || len(skill.Files) > 1
	}
	guide := ""
	if first != "" {
		guide += "\nRead these guides of the user before you start, and follow them in the whole task:\n" + first
	}
	if later != "" {
		guide += "\nYour leader chose these guides of the user for the task. Read one when you come to the work that it is for:\n" + later
	}
	if files {
		guide += "A path in a guide starts at the folder of its file. Leave the files there as they are. When this machine lacks what a guide needs, say so in your report.\n"
	}
	return guide
}

// putSkills writes the skills of a run to the server. Several at once, because each file
// waits for the server a few times.
func putSkills(ctx context.Context, conn *server.Conn, dir string, skills []Skill) error {
	if len(skills) == 0 {
		return nil
	}
	files, err := sftp.NewClient(conn.Client)
	if err != nil {
		return err
	}
	defer func() { _ = files.Close() }()
	if conn.Platform == server.PlatformWindows { // as SFTP writes a path there
		dir = "/" + strings.ReplaceAll(dir, `\`, "/")
	}
	type job struct {
		at   string
		file SkillFile
	}
	jobs, made := []job{}, map[string]bool{}
	for _, skill := range skills {
		for _, file := range skill.Files {
			at := path.Join(dir, skill.Name, file.Path)
			if folder := path.Dir(at); !made[folder] {
				if err := files.MkdirAll(folder); err != nil {
					return err
				}
				made[folder] = true
			}
			jobs = append(jobs, job{at, file})
		}
	}
	slots, failures, wait := make(chan struct{}, 16), make(chan error, len(jobs)), sync.WaitGroup{}
	for _, j := range jobs {
		slots <- struct{}{}
		wait.Go(func() {
			defer func() { <-slots }()
			if err := ctx.Err(); err != nil {
				failures <- err
				return
			}
			failures <- put(files, j.at, j.file, conn.Platform)
		})
	}
	wait.Wait()
	close(failures)
	for failure := range failures {
		err = cmp.Or(err, failure)
	}
	return err
}

func put(files *sftp.Client, at string, file SkillFile, platform string) error {
	to, err := files.Create(at)
	if err != nil {
		return err
	}
	_, err = to.Write(file.Data)
	if err == nil && file.Run && platform != server.PlatformWindows {
		err = to.Chmod(0o700)
	}
	return cmp.Or(err, to.Close())
}
