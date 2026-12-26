package box

import (
	"strings"
	"testing"
)

const goodMounts = `22 1 0:40 / / ro,relatime - overlay overlay rw,lowerdir=/x
23 22 0:44 / /proc rw,nosuid - proc proc rw
24 22 0:45 / /dev rw,nosuid - tmpfs tmpfs rw
25 24 0:46 / /dev/pts rw - devpts devpts rw
26 22 0:47 / /sys ro - sysfs sysfs ro
27 26 0:30 / /sys/fs/cgroup ro - cgroup2 cgroup rw
28 24 0:43 / /dev/mqueue rw - mqueue mqueue rw
29 24 0:48 / /dev/shm rw - tmpfs shm rw
30 22 0:49 / /run rw - tmpfs tmpfs rw
31 22 0:50 / /tmp rw - tmpfs tmpfs rw
32 22 254:1 /var/lib/docker/volumes/flow_home/_data /home/flow rw - ext4 /dev/vda1 rw
33 22 254:1 /var/lib/docker/containers/a/hosts /etc/hosts rw - ext4 /dev/vda1 rw
34 22 0:22 /docker-init /usr/sbin/docker-init ro - tmpfs tmpfs rw
35 23 0:44 /bus /proc/bus ro - proc proc rw
36 23 0:45 /null /proc/kcore rw - tmpfs tmpfs rw
`

func TestMounts(t *testing.T) {
	if err := checkMounts(goodMounts); err != nil {
		t.Fatal(err)
	}
	for name, line := range map[string]string{
		"docker socket":  "40 22 0:22 /docker.sock /var/run/docker.sock rw - tmpfs tmpfs rw",
		"socket in /run": "40 30 0:22 /docker.sock /run/docker.sock rw - tmpfs tmpfs rw",
		"home directory": "40 22 0:60 / /host rw - virtiofs mount0 rw",
		"volume swapped": "40 22 254:1 /srv/project /tasks rw - ext4 /dev/vda1 rw",
		"host /run":      "40 22 0:22 / /hostrun rw - tmpfs tmpfs rw",
		"host /dev":      "40 22 0:5 / /dev rw - devtmpfs udev rw",
		"host in /dev":   "40 24 254:1 / /dev/disk rw - ext4 /dev/vda1 rw",
		"host in /sys":   "40 24 254:1 / /sys/x rw - ext4 /dev/vda1 rw",
		"unreadable":     "40 22",
	} {
		if err := checkMounts(goodMounts + line + "\n"); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if err := checkMounts(strings.Replace(goodMounts, "/ / ro", "/ / rw", 1)); err == nil {
		t.Error("a writable main file system was accepted")
	}
}

func TestCapabilities(t *testing.T) {
	for caps, ok := range map[string]bool{
		"00000000200000c0": true, "0000000000000000": true,
		"00000000a80425fb": false, "000001ffffffffff": false, "00000000200000c1": false, "x": false,
	} {
		if err := checkCapabilities("Name:\tflow\nCapBnd:\t" + caps + "\n"); (err == nil) != ok {
			t.Errorf("%s: %v", caps, err)
		}
	}
	if checkCapabilities("") == nil {
		t.Error("a missing entry was accepted")
	}
}

func TestArguments(t *testing.T) {
	if _, err := Agent(0); err == nil {
		t.Error("agent 0")
	}
	if _, err := Agent(33); err == nil {
		t.Error("agent 33")
	}
	u, err := Agent(3)
	if err != nil || u.Name != "agent-03" || u.ID != 2003 || u.Dir != "/tasks/03" {
		t.Fatal(u, err)
	}
	argv := strings.Join(u.With("PATH=/x", "FLOW_TASK=a").argv("true", "one two"), "\n")
	for _, want := range []string{"-u\nagent-03\n--\n/usr/bin/setpriv\n--no-new-privs\n--\n/usr/bin/env\n-i\n", "PATH=/x\nFLOW_TASK=a\n/bin/sh\n-c\n", "\nflow\none two"} {
		if !strings.Contains(argv, want) {
			t.Errorf("no %q in %s", want, argv)
		}
	}
	for _, id := range []string{"", "../x", "a", "A B"} {
		if validRunID(id) == nil {
			t.Errorf("accepted %q", id)
		}
	}
}
