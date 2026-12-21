package store

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

func TestAgentSpawnRefusesIdleSameRoleWithoutReason(t *testing.T) {
	s, _, room, worker, lead := wakeFixture(t)
	if _, err := s.db.Exec(`UPDATE role SET cap_can_spawn=1 WHERE id='role_lead'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO user(id,login,pw_hash,pw_params,created_at) VALUES ('usr_spawn','spawnowner','hash','{}','now')`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO membership(project_id,user_id,role) VALUES (?,'usr_spawn','owner')`, worker.ProjectID); err != nil {
		t.Fatal(err)
	}
	spawn := func(actorKind string) (AgentCard, error) {
		var card AgentCard
		err := s.Tx(context.Background(), func(tx *Tx) error {
			var err error
			actorID := lead.ID
			if actorKind == "user" {
				actorID = "usr_spawn"
			}
			card, err = tx.SpawnAgent(SpawnInput{RoomID: room.ID, ActorKind: actorKind, ActorID: actorID,
				RoleKey: "worker", Tool: "fake", Variant: "test", Model: "test", Provider: "test",
				MachineID: worker.MachineID, Path: "/tmp/wake", KeyHash: "key"})
			return err
		})
		return card, err
	}
	if _, err := spawn("agent"); err == nil || !strings.Contains(err.Error(), worker.ID) || !strings.Contains(err.Error(), worker.Slug) {
		t.Fatalf("agent duplicate did not name the active idle worker: %v", err)
	}
	if _, err := spawn("user"); err != nil {
		t.Fatalf("person duplicate: %v", err)
	}
}

func TestAgentNamePoolUsesNumericSuffixAfterExhaustion(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	fixture := seedExecution(t, s)
	err := s.Tx(context.Background(), func(tx *Tx) error {
		for i, name := range agentNamePool {
			_, err := tx.Exec(`INSERT INTO agent(id,slug,project_id,role_id,tool,variant,model,provider,machine_id,checkout_id,key_hash,created_by,created_at) VALUES (?,?,?,?,'fake','test','test','fake',?,?,?,'owner',?)`, fmt.Sprintf("agt_pool_%d", i), name, fixture.project.ID, fixture.agent.RoleID, fixture.agent.MachineID, fixture.agent.CheckoutID, "hash", timestamp())
			if err != nil {
				return err
			}
		}
		slug, err := tx.nextAgentSlug(fixture.project.ID)
		if err != nil {
			return err
		}
		if !strings.HasSuffix(slug, "2") {
			t.Fatalf("exhausted pool slug=%q", slug)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestAgentNamePoolAvoidsProjectUserLogin(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	fixture := seedExecution(t, s)
	err := s.Tx(context.Background(), func(tx *Tx) error {
		for i, name := range agentNamePool {
			if name == "alice" {
				continue
			}
			if _, err := tx.Exec(`INSERT INTO agent(id,slug,project_id,role_id,tool,variant,model,provider,machine_id,checkout_id,key_hash,created_by,created_at) VALUES (?,?,?,?,'fake','test','test','fake',?,?,?,'owner',?)`, fmt.Sprintf("agt_taken_%d", i), name, fixture.project.ID, fixture.agent.RoleID, fixture.agent.MachineID, fixture.agent.CheckoutID, "hash", timestamp()); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`INSERT INTO user(id,login,pw_hash,pw_params,created_at) VALUES ('usr_alice','Alice','hash','{}',?)`, timestamp()); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO membership(project_id,user_id,role) VALUES (?,'usr_alice','viewer')`, fixture.project.ID); err != nil {
			return err
		}
		slug, err := tx.nextAgentSlug(fixture.project.ID)
		if err != nil {
			return err
		}
		if !strings.HasSuffix(slug, "2") {
			t.Fatalf("human login collision: %q", slug)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestPickAgentSlugNumbersTheNamesOncePoolIsUsedUp(t *testing.T) {
	taken := map[string]bool{}
	name, err := pickAgentSlug(taken)
	if err != nil || !ValidAgentSlug(name) || taken[name] {
		t.Fatalf("first pick %q %v", name, err)
	}
	for _, base := range agentNamePool {
		taken[base] = true
	}
	for i := 0; i < 20; i++ {
		name, err := pickAgentSlug(taken)
		if err != nil || !ValidAgentSlug(name) || !strings.HasSuffix(name, "2") || taken[name] || !taken[strings.TrimSuffix(name, "2")] {
			t.Fatalf("pick with the pool used up: %q %v", name, err)
		}
	}
	// Only some of the pool is taken: the free names are all that comes back.
	taken = map[string]bool{}
	for _, base := range agentNamePool[1:] {
		taken[base] = true
	}
	for i := 0; i < 20; i++ {
		if name, err := pickAgentSlug(taken); err != nil || name != agentNamePool[0] {
			t.Fatalf("pick with one name free: %q %v, want %q", name, err, agentNamePool[0])
		}
	}
}

// A group tag wins over a name in a mention, so no agent can be called one.
func TestValidAgentSlugRefusesGroupTags(t *testing.T) {
	for _, tag := range []string{"all", "here", "channel", "everyone", "ais", "humans"} {
		if ValidAgentSlug(tag) {
			t.Errorf("%q is a group tag and must not be an agent name", tag)
		}
	}
	for _, name := range agentNamePool {
		if !ValidAgentSlug(name) {
			t.Errorf("pool name %q must be a valid agent name", name)
		}
	}
}

func TestSuggestAgentSlugNeverAnswersTheExcludedName(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	fixture := seedExecution(t, s)
	err := s.Tx(context.Background(), func(tx *Tx) error {
		for i, name := range agentNamePool {
			if name == "alice" || name == "bob" {
				continue
			}
			if _, err := tx.Exec(`INSERT INTO agent(id,slug,project_id,role_id,tool,variant,model,provider,machine_id,checkout_id,key_hash,created_by,created_at) VALUES (?,?,?,?,'fake','test','test','fake',?,?,?,'owner',?)`, fmt.Sprintf("agt_excl_%d", i), name, fixture.project.ID, fixture.agent.RoleID, fixture.agent.MachineID, fixture.agent.CheckoutID, "hash", timestamp()); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 20; i++ {
		got, err := s.SuggestAgentSlug(t.Context(), fixture.project.ID, "Alice")
		if err != nil || got != "bob" {
			t.Fatalf("suggestion excluding alice = %q, %v; want bob", got, err)
		}
	}
	if got, err := s.SuggestAgentSlug(t.Context(), fixture.project.ID, ""); err != nil || (got != "alice" && got != "bob") {
		t.Fatalf("suggestion without exclude = %q, %v", got, err)
	}
}

func TestSuggestAgentSlugNeverAnswersAnyOfSeveralExcludedNames(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	fixture := seedExecution(t, s)
	for i := 0; i < 20; i++ {
		got, err := s.SuggestAgentSlug(t.Context(), fixture.project.ID, "alice", "Bob")
		if err != nil || got == "alice" || got == "bob" {
			t.Fatalf("suggestion excluding alice and bob = %q, %v; want neither", got, err)
		}
	}
}

// The spawn card fills machine_is_host from machine.is_host like the other
// card paths, so the spawn answer and the room's cards cannot disagree about
// the same agent.
func TestSpawnCardCarriesMachineIsHost(t *testing.T) {
	s, _ := testStore(t, Options{})
	fixture := seedExecution(t, s)
	if _, err := s.db.Exec(`INSERT INTO user(id,login,pw_hash,pw_params,created_at) VALUES ('usr_spawnhost','spawnowner','hash','{}','now')`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO membership(project_id,user_id,role) VALUES (?,'usr_spawnhost','owner')`, fixture.project.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO machine(id,name,key_hash,approved,is_host) VALUES ('mch_remote','remote','hash',1,0)`); err != nil {
		t.Fatal(err)
	}
	sp := fixture
	err := s.Tx(context.Background(), func(tx *Tx) error {
		room, err := tx.CreateRoom(Room{ProjectID: fixture.project.ID, Kind: "task", Title: "tasks", CreatedBy: "usr_spawnhost"})
		if err != nil {
			return err
		}
		sp.room = room
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	spawn := func(machineID string) AgentCard {
		var card AgentCard
		err := s.Tx(context.Background(), func(tx *Tx) error {
			var err error
			card, err = tx.SpawnAgent(SpawnInput{RoomID: sp.room.ID, ActorKind: "user", ActorID: "usr_spawnhost",
				RoleKey: "worker", Tool: "fake", Variant: "test", Model: "test", Provider: "test",
				MachineID: machineID, Path: "/tmp/spawn-host", KeyHash: "key"})
			return err
		})
		if err != nil {
			t.Fatalf("spawn on %s: %v", machineID, err)
		}
		return card
	}
	if card := spawn("mch_test"); !card.MachineIsHost {
		t.Fatalf("spawn card on the host machine says machine_is_host=false: %+v", card)
	}
	if card := spawn("mch_remote"); card.MachineIsHost {
		t.Fatalf("spawn card on a remote machine says machine_is_host=true: %+v", card)
	}
}

// The pool grew once by 242 approved names; this pins the exact composition so a later edit cannot silently
// reorder the original names or drop part of the addition: the first 101 entries must be the original pool in its original order, the
// next 242 must be the approved names in file order.
var wantAgentNamePool = []string{
	"alice", "bob", "carol", "dave", "eve", "frank", "grace", "hugo", "iris", "jack",
	"kate", "leo", "mia", "nate", "olive", "pete", "quinn", "ruth", "sam", "tina",
	"vera", "will", "xena", "yara", "zeke", "amy", "ben", "cora", "dan", "ella",
	"finn", "gina", "hal", "ivy", "jade", "kai", "lena", "max", "nora", "otto",
	"piper", "rhea", "seth", "theo", "una", "vince", "wren", "xavi", "yuki", "zoe",
	"arlo", "beth", "cleo", "drew", "elsa", "felix", "gus", "hana", "ian", "june",
	"kira", "luna", "milo", "nina", "owen", "penny", "rex", "sage", "tara", "uma",
	"vlad", "wade", "xio", "yann", "zane", "ada", "boris", "cass", "deon", "emma",
	"ford", "gwen", "hans", "ines", "jonas", "kyra", "lars", "mona", "nils", "opal",
	"pia", "quin", "remi", "sven", "tessa", "umar", "viv", "wes", "xan", "yael",
	"zeno", "abel", "adam", "alba", "alma", "amos", "anja", "anna", "ari", "asa",
	"ash", "aster", "axel", "basil", "bea", "bela", "bram", "bria", "bruno", "cai",
	"cal", "cara", "cato", "cece", "ciro", "clara", "cole", "dana", "dara", "della",
	"dex", "dina", "dion", "dora", "duke", "edda", "eli", "elio", "emil", "enzo",
	"erin", "esme", "ezra", "fay", "fern", "fido", "flo", "flynn", "fran", "freya",
	"gail", "gale", "gemma", "gil", "glen", "greta", "gunn", "hale", "hazel", "heidi",
	"hera", "hilda", "holt", "honor", "ida", "igor", "ilse", "imre", "inga", "isla",
	"ivan", "jana", "jett", "joan", "jodi", "joel", "jory", "jude", "jules", "juno",
	"kade", "kali", "karl", "kass", "keir", "kemp", "kit", "knut", "koda", "lana",
	"lark", "leif", "lexi", "lia", "lily", "lior", "liv", "lola", "lorn", "lou",
	"lyle", "lyra", "mabel", "mace", "mara", "mavis", "maya", "mel", "merle", "mika",
	"mira", "moss", "myra", "nadia", "nell", "neve", "nico", "nola", "noor", "nova",
	"nyla", "odin", "ola", "olaf", "omar", "orla", "oscar", "oswin", "pax", "paz",
	"perry", "petra", "phil", "pim", "polly", "posy", "priya", "rafe", "ralf", "ravi",
	"reed", "rena", "rhys", "rina", "rita", "roan", "rory", "rosa", "rune", "ryan",
	"sasha", "saul", "scout", "shay", "sid", "sigrid", "silas", "sky", "sol", "sora",
	"stan", "sue", "suki", "tad", "tal", "tam", "tate", "teo", "thea", "tilda",
	"tobi", "tor", "troy", "tycho", "ugo", "ula", "ulla", "uri", "ursa", "val",
	"vale", "vanya", "vesna", "vic", "vida", "vito", "wally", "wanda", "wilma", "wynn",
	"xander", "xia", "yago", "yana", "yuri", "yves", "zara", "zed", "zelda", "zia",
	"ziva", "zola", "alder", "aria", "bay", "birch", "briar", "cedar", "clay", "dale",
	"dune", "eden", "elm", "fable", "fen", "flint", "gray", "hart", "heath", "holly",
	"iona", "jasper", "juniper", "kestrel", "lake", "linden", "maple", "marsh", "moor", "oak",
	"pike", "reef", "ridge", "robin", "rook", "rowan", "rush", "sable", "sorrel", "teal",
	"thorn", "willow", "yarrow",
}

func TestAgentNamePoolExactComposition(t *testing.T) {
	if len(agentNamePool) != len(wantAgentNamePool) {
		t.Fatalf("agentNamePool holds %d names, want %d", len(agentNamePool), len(wantAgentNamePool))
	}
	for i, name := range wantAgentNamePool {
		if agentNamePool[i] != name {
			t.Fatalf("agentNamePool[%d] = %q, want %q", i, agentNamePool[i], name)
		}
	}
}

func TestAgentNamePoolNoDuplicates(t *testing.T) {
	seen := map[string]bool{}
	for _, name := range agentNamePool {
		if seen[name] {
			t.Errorf("agentNamePool holds %q twice", name)
		}
		seen[name] = true
	}
}
