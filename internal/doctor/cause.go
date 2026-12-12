// SPDX-License-Identifier: GPL-3.0-or-later

package doctor

import (
	"context"
	"errors"
	"net"
	"strconv"
	"time"

	"github.com/Pnakoryn/mimamori/internal/provider"
)

// unreachable says in the owner's words why service at addr could not be reached, decided
// from the error's type, not its text: no answer in time, a host name that is not known,
// nothing listening (then ask follows, a question about the likely cause). within is how
// long the check waited. It returns "" for any other error; the caller then gives its own hint.
func unreachable(err error, service, addr, ask string, within time.Duration) string {
	var ne net.Error
	var dns *net.DNSError
	var op *net.OpError
	switch {
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &ne) && ne.Timeout():
		wait := within.String()
		if within >= time.Second && within%time.Second == 0 {
			wait = strconv.Itoa(int(within/time.Second)) + " seconds"
		}
		return service + " did not answer within " + wait + " at " + addr + ". Is the address right, and is it running?"
	case errors.As(err, &dns) && dns.IsNotFound:
		return "The host name " + dns.Name + " is not known on this network. Is the address of " + service + " spelled right?"
	case errors.As(err, &op) && op.Op == "dial":
		s := "Nothing answers at " + addr + "."
		if ask != "" {
			s += " " + ask
		}
		return s
	}
	return ""
}

// addrOf is the address of an instance for a hint: its url setting, else a description.
func addrOf(inst provider.Instance) string {
	if u, ok := inst.Settings["url"].(string); ok && u != "" {
		return u
	}
	return "the address of " + inst.Name
}

// hintFor is the hint for err: the unreachable sentence when the error's type tells the
// cause, otherwise fallback.
func (r *runner) hintFor(err error, service, addr, ask, fallback string) string {
	if h := unreachable(err, service, addr, ask, r.o.CheckTimeout); h != "" {
		return h
	}
	return fallback
}
