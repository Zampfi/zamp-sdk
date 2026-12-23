package proc

import (
	"os/user"
	"testing"
)

func TestHomeDirWithoutHOME(t *testing.T) {
	t.Setenv("HOME", "/somewhere")
	if got, err := HomeDir(); got != "/somewhere" || err != nil {
		t.Errorf("HOME: %q, %v", got, err)
	}
	t.Setenv("HOME", "")
	me, err := user.Current()
	if err != nil {
		t.Skip("the system does not know this user: ", err)
	}
	if got, err := HomeDir(); got != me.HomeDir || err != nil {
		t.Errorf("no HOME: %q, %v; the password database says %q", got, err, me.HomeDir)
	}
}
