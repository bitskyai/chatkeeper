//go:build !noslack && !windows

package web

import (
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"testing"
)

// The oracle is a set of actor IDs intersected by hand, not approved(),
// bothRules(), or authorizersUnder(). Reintroducing dropped authorizers or
// accepting an old reaction newly allowed by any intermediate rule fails it.
func TestDeleteCarryRandomSequences(t *testing.T) {
	for seed := int64(0); seed < 32; seed++ {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			rng := rand.New(rand.NewSource(seed))
			actors := []string{"UOWNER", "UBEN", "UDEPLOY"}
			cleanup := "{enabled: true, token_env: WORKFLOW_DELETE_TOKEN, approval: {who: owner, owners: [UOWNER, UBEN], reactions: [wastebasket]}}"
			f, before := scheduleCarry(t, cleanup, []string{"UOWNER", "UBEN"}, "UDEPLOY")
			owners := []string{"UOWNER", "UBEN"}
			survivors := slices.Clone(owners)
			live := map[string]bool{"UOWNER": true, "UBEN": true, "UDEPLOY": true}
			var previous []authorizer
			terminal := false
			for hop := 0; hop < 1+int(seed%5); hop++ {
				// Removal can happen before or after any change, without a live event.
				if rng.Intn(3) == 0 {
					actor := actors[rng.Intn(len(actors))]
					f.dropReaction("wastebasket", actor)
					live[actor] = false
				}
				next := []string{}
				for _, actor := range actors {
					if rng.Intn(2) == 0 {
						next = append(next, actor)
					}
				}
				if len(next) == 0 {
					next = []string{"UNOBODY"}
				}
				if slices.Equal(next, owners) {
					next = append(next, fmt.Sprintf("UEXTRA%d", hop))
				}
				f.change("owners: ["+strings.Join(owners, ", ")+"],", "owners: ["+strings.Join(next, ", ")+"],")
				owners = next
				survivors = slices.DeleteFunc(survivors, func(actor string) bool { return !slices.Contains(next, actor) })
				rec := f.carried()
				if len(survivors) == 0 || rec == nil {
					terminal = true
				}
				if terminal {
					if rec != nil {
						t.Fatal("lost authorization returned", rec)
					}
				} else {
					if rec == nil {
						t.Fatalf("valid authorizers lost: hop %d survivors %v live %v state %+v", hop, survivors, live, f.deleteState())
					}
					if rec.originEpoch != before.Epoch || rec.hops != hop+1 {
						t.Fatal("origin or hop changed", rec)
					}
					got := []string{}
					for _, a := range rec.authorizers {
						got = append(got, a.Actor)
						if hop > 0 && !slices.Contains(previous, a) {
							t.Fatal("authorizers grew", previous, rec.authorizers)
						}
					}
					for _, actor := range got {
						if !slices.Contains(survivors, actor) {
							t.Fatalf("actor %s did not approve every rule: %v", actor, survivors)
						}
					}
					previous = slices.Clone(rec.authorizers)
				}
				if seed%2 == 0 {
					f.restartCarry()
				}
			}
			if rng.Intn(2) == 0 {
				actor := actors[rng.Intn(len(actors))]
				f.dropReaction("wastebasket", actor)
				live[actor] = false
			}
			allowed := false
			for _, reaction := range previous {
				allowed = allowed || live[reaction.Actor]
			}
			f.makeDue()
			f.process()
			f.process()
			want := 0
			if allowed && !terminal {
				want = 1
			}
			if got := f.fake.Calls("chat.delete"); got != want {
				t.Fatalf("delete calls %d want %d; survivors %v live %v", got, want, survivors, live)
			}
			if f.carried() != nil {
				t.Fatal("terminal carry left")
			}
		})
	}
}
