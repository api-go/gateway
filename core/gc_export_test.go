package gateway

import "context"

func (m *Manager) PruneArtifactsForTest() error { return m.pruneArtifacts(context.Background()) }
