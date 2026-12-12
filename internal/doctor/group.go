// SPDX-License-Identifier: GPL-3.0-or-later

package doctor

// GroupReport is the outcome of the checks of one connection group.
type GroupReport struct {
	Group   string   `json:"group"`
	Failed  bool     `json:"failed"`
	Results []Result `json:"results"`
}
