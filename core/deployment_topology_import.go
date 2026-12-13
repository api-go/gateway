package gateway

import (
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/api-go/cast"
)

func importDeploymentRelations(conf Config, input io.Reader) error {
	data, err := io.ReadAll(io.LimitReader(input, (2<<20)+1))
	if err != nil || len(data) > 2<<20 {
		return errors.New("could not read topology import")
	}
	topology, err := cast.FromJSON[struct{ Edges [][]string }](data)
	if err != nil || len(topology.Edges) == 0 {
		return errors.New("expected a topology with edges")
	}
	incoming := map[string]map[string]int{}
	for _, edge := range topology.Edges {
		if len(edge) < 2 || !deploymentNameValid(edge[0]) || !deploymentNameValid(edge[1]) || edge[0] == edge[1] {
			return errors.New("invalid topology edge")
		}
		if incoming[edge[1]] == nil {
			incoming[edge[1]] = map[string]int{}
		}
		incoming[edge[1]][edge[0]] = 1
	}
	m, err := NewManager(conf, nil)
	if err != nil {
		return err
	}
	defer m.Close()
	added := 0
	err = m.changeDeployments(func(state *deploymentState) error {
		added = 0
		for target, callers := range incoming {
			if _, exists := state.Relations[target]; exists {
				continue
			}
			for _, app := range state.Apps {
				if (app.ID == target || app.Service == target) && app.Callers != nil {
					callers = nil
					break
				}
			}
			if callers != nil {
				state.Relations[target] = callers
				added += len(callers)
			}
		}
		return nil
	})
	if err == nil {
		fmt.Fprintf(os.Stdout, "Imported %d display relations\n", added)
	}
	return err
}
