// SPDX-License-Identifier: GPL-3.0-or-later

//go:build live

package live

import "fmt"

func sprintf(format string, args ...any) string { return fmt.Sprintf(format, args...) }
