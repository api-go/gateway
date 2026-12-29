//go:build darwin && cgo

package gateway

/*
#include <libproc.h>
#include <sys/proc.h>
#include <unistd.h>
static unsigned long long identity(int pid, char *path) {
 struct proc_bsdinfo b;
 if(proc_pidinfo(pid, PROC_PIDTBSDINFO,0,&b,sizeof b)!=sizeof b ||
    b.pbi_uid!=geteuid() || b.pbi_pgid!=pid || b.pbi_status==SZOMB ||
    proc_pidpath(pid,path,PROC_PIDPATHINFO_MAXSIZE)<=0) return 0;
 return b.pbi_start_tvsec*1000000ULL + b.pbi_start_tvusec;
}
*/
import "C"
import (
	"fmt"
	"github.com/api-go/cast"
	"github.com/api-go/file"
	"golang.org/x/sys/unix"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
)

type processTicket struct {
	ID, Revision, Path string
	PID                int
	Start              uint64
}

func (t processTicket) valid() bool {
	if t.PID <= 1 || t.Start == 0 {
		return false
	}
	start, path := processIdentity(t.PID)
	return start == t.Start && path == t.Path
}
func processIdentity(pid int) (uint64, string) {
	var buf [C.PROC_PIDPATHINFO_MAXSIZE]C.char
	stamp := C.identity(C.int(pid), &buf[0])
	return uint64(stamp), C.GoString(&buf[0])
}
func prepareHandoff(cmd *exec.Cmd) {
	if os.Getenv("SERVICE_LAUNCHD") != "" {
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	}
}
func (m *Manager) ticketPath(id string) string {
	return filepath.Join(m.config.DataDir, "deployment", "handoff-"+id)
}
func (m *Manager) rememberProcess(p *managedProcess) error {
	if p.cmd.SysProcAttr == nil {
		return nil
	}
	app := p.release.App
	pid := p.cmd.Process.Pid
	start, path := processIdentity(pid)
	expected, err := filepath.EvalSymlinks(p.cmd.Path)
	if err != nil || start == 0 || path != expected {
		return fmt.Errorf("cannot verify local process %s", app.ID)
	}
	raw, err := cast.ToJSON(processTicket{app.ID, app.Revision, path, pid, start})
	if err != nil {
		return err
	}
	data, err := m.seal([]byte(raw))
	if err != nil {
		return err
	}
	dst := m.ticketPath(app.ID)
	if err = file.Write(dst+".next", data); err != nil {
		return err
	}
	if err = os.Rename(dst+".next", dst); err != nil {
		return err
	}
	p.preserve = true
	return nil
}
func (m *Manager) adoptProcess(r deploymentRelease) *managedProcess {
	if os.Getenv("SERVICE_LAUNCHD") == "" {
		return nil
	}
	app := r.App
	data, err := file.Read(m.ticketPath(app.ID))
	if err != nil {
		return nil
	}
	raw, err := m.open(data)
	if err != nil {
		return nil
	}
	t, err := cast.FromJSON[processTicket](string(raw))
	if err != nil || t.ID != app.ID || t.Revision != app.Revision || !t.valid() {
		return nil
	}
	fd, err := unix.Kqueue()
	if err != nil {
		return nil
	}
	unix.CloseOnExec(fd)
	event := unix.Kevent_t{Ident: uint64(t.PID), Filter: unix.EVFILT_PROC, Flags: unix.EV_ADD | unix.EV_ONESHOT, Fflags: unix.NOTE_EXIT}
	if _, err = unix.Kevent(fd, []unix.Kevent_t{event}, nil, nil); err != nil || !t.valid() {
		unix.Close(fd)
		return nil
	}
	proc, err := os.FindProcess(t.PID)
	if err != nil {
		unix.Close(fd)
		return nil
	}
	p := &managedProcess{cmd: &exec.Cmd{Process: proc}, done: make(chan struct{}), release: r, preserve: true, verify: t.valid}
	go func() {
		defer unix.Close(fd)
		defer close(p.done)
		var events [1]unix.Kevent_t
		for {
			if _, e := unix.Kevent(fd, nil, events[:], nil); e != unix.EINTR {
				return
			}
		}
	}()
	return p
}
