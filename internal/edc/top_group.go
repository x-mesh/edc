package edc

import "time"

type topGroupOptions struct {
	group, inventoryPath, tokenFile, caFile string
	port                                    int
	interval                                time.Duration
	count                                   int
	json                                    bool
	jsonPath                                string
	top                                     int
	rank                                    topView
	noHeader                                bool
	interactive                             bool
	version                                 string
}

func runTopGroup(options topGroupOptions) int { return 2 }
