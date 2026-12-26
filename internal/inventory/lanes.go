package inventory

import (
	"cmp"
	"hash/fnv"
	"slices"
)

// Lanes is how many colours the branches of one repository share. They pass
// the colour vision check side by side, which a longer list does not.
const Lanes = 4

// setLanes gives every branch its place in the drawing of its repository.
// Lane 0 is the trunk: the main checkout, or a folder that is no git checkout.
// Every other branch forks from it with a colour from 1 to Lanes.
//
// The name of a branch picks its colour, so a branch that exists in two
// repositories tends to look the same in both. It takes the next free colour
// when another one has the first. A stopped branch is drawn in grey: the ones
// that run or sleep choose before it, and up to four of them never look alike.
func setLanes(instances []Instance) {
	byRepo := map[string][]*Instance{}
	for i := range instances {
		if in := &instances[i]; in.Repo != "" { // else it is a repository of its own
			byRepo[in.Repo] = append(byRepo[in.Repo], in)
		}
	}
	for _, branches := range byRepo {
		trunk := slices.MinFunc(branches, func(a, b *Instance) int {
			return cmp.Or(cmp.Compare(trunkRank(a), trunkRank(b)), cmp.Compare(a.Branch, b.Branch), cmp.Compare(a.Project, b.Project))
		})
		slices.SortFunc(branches, func(a, b *Instance) int {
			return cmp.Or(cmp.Compare(restRank(a), restRank(b)), cmp.Compare(a.Branch, b.Branch), cmp.Compare(a.Project, b.Project))
		})
		taken := map[int]bool{}
		for _, in := range branches {
			if in == trunk && in.IsMain {
				continue
			}
			h := fnv.New32a()
			h.Write([]byte(in.Branch))
			lane := int(h.Sum32()%Lanes) + 1
			for taken[lane] {
				lane = lane%Lanes + 1
			}
			in.Lane, taken[lane] = lane, true
			if len(taken) == Lanes { // every colour is in use: begin again
				taken = map[int]bool{}
			}
		}
	}
}

// trunkRank finds the trunk. A main checkout can have an environment for each
// branch that it had checked out: only one of them is the trunk.
func trunkRank(in *Instance) int {
	switch {
	case in.IsMain && in.Branch == "main":
		return 0
	case in.IsMain && in.Branch == "master":
		return 1
	case in.IsMain:
		return 2
	}
	return 3
}

// restRank lets the branches that run or sleep choose before the stopped ones.
func restRank(in *Instance) int {
	if in.State == StateStopped && !in.Sleeping && !in.IdlePending {
		return 1
	}
	return 0
}
