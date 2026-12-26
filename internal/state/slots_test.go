package state

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"testing"
	"time"
)

func TestSlotHolder(t *testing.T) {
	root := os.Getenv("FLOW_TEST_SLOT")
	if root == "" {
		t.Skip("helper process")
	}
	if _, err := (Store{Root: root}).Slot(t.Context(), 1, nil, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	fmt.Println("held")
	time.Sleep(time.Minute)
}

func TestSlotFreedWhenOwnerIsKilled(t *testing.T) {
	s := Store{Root: t.TempDir()}
	cmd := exec.Command(os.Args[0], "-test.run=^TestSlotHolder$")
	cmd.Env = append(os.Environ(), "FLOW_TEST_SLOT="+s.Root)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Wait()
	defer cmd.Process.Kill()
	if line, err := bufio.NewReader(out).ReadString('\n'); err != nil || line != "held\n" {
		t.Fatal(line, err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	waited := 0
	queue := func() error { waited++; return nil }
	if _, err := s.Slot(ctx, 1, nil, queue); !errors.Is(err, context.DeadlineExceeded) || waited != 1 {
		t.Fatal(err, waited)
	}
	cmd.Process.Kill()
	ctx, cancel = context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	release, err := s.Slot(ctx, 1, nil, queue)
	if err != nil {
		t.Fatal(err)
	}
	release()
}
