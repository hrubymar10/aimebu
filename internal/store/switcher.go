package store

import "context"

type SwitcherAgent struct {
	ID       string           `json:"id"`
	Slug     string           `json:"slug"`
	Name     string           `json:"name"`
	Role     string           `json:"role"`
	Room     *SwitcherRoom    `json:"room"`
	Project  *SwitcherProject `json:"project"`
	Tool     string           `json:"tool"`
	Desired  string           `json:"desired"`
	Observed string           `json:"observed"`
	Running  bool             `json:"running"`
}

type SwitcherRoom struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// SwitcherProject names the agent's project, so the affected-agents card can group the agents by project and label them without a raw id.
type SwitcherProject struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// SwitcherHidden counts the host agents of the projects the viewer is not a member of: they are counted only, never listed.
type SwitcherHidden struct {
	Agents   int `json:"agents"`
	Projects int `json:"projects"`
}

// SwitcherAgents lists the agents whose tool login would change on the host and that the viewer may see (a member of the agent's project);
// the agents of the viewer's other projects come back only as counts, so a viewer never learns an agent of a project it cannot see.
func (s *Store) SwitcherAgents(ctx context.Context, machineID, tool, viewerID string) ([]SwitcherAgent, SwitcherHidden, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return nil, SwitcherHidden{}, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT a.id,a.slug,a.slug,ro.role_key,a.tool,a.desired,a.observed,
		(a.observed IN ('in_turn','interrupting') OR EXISTS(SELECT 1 FROM turn t WHERE t.agent_id=a.id AND t.exec IN ('pending','running'))),
		COALESCE(r.id,''),COALESCE(r.title,''),p.id,p.name,
		EXISTS(SELECT 1 FROM membership m WHERE m.project_id=a.project_id AND m.user_id=?)
		FROM agent a JOIN role ro ON ro.id=a.role_id JOIN project p ON p.id=a.project_id
		LEFT JOIN room r ON r.id=a.home_room_id
		WHERE a.machine_id=? AND a.tool=?
		AND ((a.revoked_at IS NULL AND a.desired!='stopped') OR a.observed IN ('in_turn','interrupting')
		OR EXISTS(SELECT 1 FROM turn t WHERE t.agent_id=a.id AND t.exec IN ('pending','running')))
		ORDER BY a.slug,a.id`, viewerID, machineID, tool)
	if err != nil {
		return nil, SwitcherHidden{}, err
	}
	defer rows.Close()
	out := []SwitcherAgent{}
	hiddenProjects := map[string]bool{}
	hidden := SwitcherHidden{}
	for rows.Next() {
		var a SwitcherAgent
		var room SwitcherRoom
		var project SwitcherProject
		var visible bool
		if err := rows.Scan(&a.ID, &a.Slug, &a.Name, &a.Role, &a.Tool, &a.Desired, &a.Observed, &a.Running, &room.ID, &room.Name, &project.ID, &project.Name, &visible); err != nil {
			return nil, SwitcherHidden{}, err
		}
		if room.ID != "" {
			a.Room = &room
		}
		if !visible {
			hidden.Agents++
			hiddenProjects[project.ID] = true
			continue
		}
		a.Project = &project
		out = append(out, a)
	}
	hidden.Projects = len(hiddenProjects)
	return out, hidden, rows.Err()
}
