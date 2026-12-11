//go:build linux && !android

package accountegress

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ssine/mira/node/internal/hostlock"
	"golang.org/x/sys/unix"
)

// The privileged preparer reads only a bounded numeric listener setting. A
// user-owned installation cannot supply executable paths or kernel objects.
func setupPort(root *os.Root, id string) (int, error) {
	f, e := root.OpenFile(filepath.Join(id, "config.json"), os.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW, 0)
	if e != nil {
		return 0, e
	}
	defer f.Close()
	st, e := f.Stat()
	if e != nil {
		return 0, e
	}
	if !st.Mode().IsRegular() || st.Size() > 16384 {
		return 0, errors.New("invalid account configuration")
	}
	raw, e := io.ReadAll(io.LimitReader(f, 16385))
	if e != nil {
		return 0, e
	}
	var cfg struct {
		Port int `json:"listenPort"`
	}
	if len(raw) > 16384 || json.Unmarshal(raw, &cfg) != nil || cfg.Port <= 0 || cfg.Port > 65535 {
		return 0, errors.New("invalid account listener")
	}
	return cfg.Port, nil
}

// The launching user needs to traverse the root-owned coordination directories
// even when setup runs from a service with UMask=0077.
func guardDirectory(path string, existingOK bool) error {
	if err := os.Mkdir(path, 0755); err != nil && !(existingOK && os.IsExist(err)) {
		return err
	}
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	var st unix.Stat_t
	if err = unix.Fstat(fd, &st); err != nil {
		return err
	}
	if st.Uid != 0 {
		return errors.New("kernel policy directory must be owned by root")
	}
	return unix.Fchmod(fd, 0755)
}

func GuardSetupCommand(args []string) error {
	f := flag.NewFlagSet("egress-guard-setup", flag.ContinueOnError)
	root := f.String("account-dir", "", "absolute account-egress directory")
	parent := f.String("cgroup-parent", "", "absolute delegated cgroup")
	uid := f.Int("uid", -1, "launching Unix user ID")
	gid := f.Int("gid", -1, "launching Unix group ID")
	managed := f.Bool("watch-requests", false, "publish availability of installed systemd request handling")
	mount := f.Bool("mount-bpffs", false, "mount bpffs at /sys/fs/bpf if absent")
	if e := f.Parse(args); e != nil {
		return e
	}
	if os.Geteuid() != 0 {
		return errGuardPermission
	}
	if !filepath.IsAbs(*root) || !strings.HasPrefix(filepath.Clean(*parent)+"/", "/sys/fs/cgroup/") || *uid < 0 || *gid < 0 {
		return errors.New("--account-dir, --cgroup-parent, --uid and --gid are required")
	}
	if *mount {
		var st unix.Statfs_t
		if e := unix.Statfs("/sys/fs/bpf", &st); e != nil {
			return e
		}
		if st.Type != unix.BPF_FS_MAGIC {
			if st.Type != unix.SYSFS_MAGIC {
				return errors.New("unexpected filesystem at /sys/fs/bpf")
			}
			if e := unix.Mount("bpf", "/sys/fs/bpf", "bpf", unix.MS_NOSUID|unix.MS_NODEV|unix.MS_NOEXEC, "mode=0755"); e != nil {
				return e
			}
		}
	}
	if e := guardDirectory(filepath.Dir(admissionDir(*root)), true); e != nil {
		return e
	}
	if e := guardDirectory(admissionDir(*root), true); e != nil {
		return e
	}
	lock, e := hostlock.Acquire(context.Background(), filepath.Join(admissionDir(*root), "setup.lock"), 3*time.Second)
	if e != nil {
		return e
	}
	defer lock.Close()
	if *managed {
		if e = writeAtomic(filepath.Join(admissionDir(*root), "managed"), []byte("1\n"), 0644); e != nil {
			return e
		}
	}
	entries, e := os.ReadDir(*root)
	if os.IsNotExist(e) {
		return nil
	}
	if e != nil {
		return e
	}
	base, e := os.OpenRoot(*root)
	if e != nil {
		return e
	}
	defer base.Close()
	var result error
	for _, d := range entries {
		if !d.IsDir() || !accountIDPattern.MatchString(d.Name()) {
			continue
		}
		id := d.Name()
		port, e := setupPort(base, id)
		if e != nil && !os.IsNotExist(e) {
			result = errors.Join(result, e)
			continue
		}
		configured := e == nil
		a, e := readAdmission(*root, id)
		if e == nil {
			if configured && a.Port == port && a.Policy == guardPolicyDigest() {
				var st unix.Stat_t
				if unix.Stat(a.Group, &st) == nil && st.Ino == a.Inode {
					continue
				}
			}
			group := filepath.Join(*parent, brokerName(*root)[:24]+"-"+id)
			if group != a.Group || a.Pins != filepath.Join("/sys/fs/bpf", brokerName(*root), id) {
				result = errors.Join(result, errors.New("existing account guard uses a different parent"))
				continue
			}
			// Removing a populated cgroup fails in the kernel; an in-flight clone
			// into a removed group fails before executing the target.
			if e = os.Remove(group); e != nil && !os.IsNotExist(e) {
				result = errors.Join(result, e)
				continue
			}
			if e = os.RemoveAll(a.Pins); e != nil {
				result = errors.Join(result, e)
				continue
			}
			if e = os.Remove(bindingState(*root, id)); e != nil {
				result = errors.Join(result, e)
				continue
			}
		} else if !os.IsNotExist(e) {
			result = errors.Join(result, e)
			continue
		}
		if configured {
			result = errors.Join(result, provisionLinux(*root, id, *parent, *uid, *gid, port))
		}
	}
	return result
}
