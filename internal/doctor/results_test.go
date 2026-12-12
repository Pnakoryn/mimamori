// SPDX-License-Identifier: GPL-3.0-or-later

package doctor

func results(rep *Report, name string) []Result {
	var out []Result
	for _, res := range rep.Results {
		if res.Name == name {
			out = append(out, res)
		}
	}
	return out
}
