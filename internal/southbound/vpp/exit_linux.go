package vpp

import (
	"fmt"
	"os"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// A pidfd stays tied to the original task even if its PID is recycled.
// Only watch local VPP processes; an API peer can use a different PID namespace.
func watchVPPExit(pid uint32) (func() bool, func(), error) {
	fd, err := unix.PidfdOpen(int(pid), 0)
	if err != nil {
		return nil, nil, err
	}
	comm, err := os.ReadFile(fmt.Sprintf("/proc/%d/comm", pid))
	name := strings.TrimSpace(string(comm))
	if err != nil || (name != "vpp_main" && name != "vpp") {
		_ = unix.Close(fd)
		return nil, nil, fmt.Errorf("cannot identify local VPP PID %d", pid)
	}
	// pidfd becomes readable after the kernel tears down VPP's large address
	// space. A pinned proc file can reveal exit in progress much earlier.
	stat, _ := os.Open(fmt.Sprintf("/proc/%d/stat", pid))
	closeFD := func() {
		if stat != nil {
			_ = stat.Close()
		}
		_ = unix.Close(fd)
	}
	fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
	var buf [512]byte
	return func() bool {
		n, err := unix.Poll(fds, 0)
		if err == nil && n == 1 && fds[0].Revents&(unix.POLLIN|unix.POLLHUP) != 0 {
			return true
		}
		if stat == nil {
			return false
		}
		n, _ = stat.ReadAt(buf[:], 0)
		return taskExiting(string(buf[:n]))
	}, closeFD, nil
}

func taskExiting(stat string) bool {
	// proc_pid_stat(5) field 9 is the task flags. PF_EXITING is a Linux
	// implementation detail: use only as a hint, never to authorize replay.
	const pfExiting = 0x4
	end := strings.LastIndexByte(stat, ')')
	if end < 0 {
		return false
	}
	fields := strings.Fields(stat[end+1:])
	if len(fields) < 7 {
		return false
	}
	flags, err := strconv.ParseUint(fields[6], 10, 64)
	return err == nil && flags&pfExiting != 0
}
