package gateway

import "bytes"

func (m *Manager) DNSDeploymentForTest(addr string) ([]string, bool) {
	env, err := m.deploymentEnvironment(deploymentApp{Image: "process"}, nil)
	if err != nil || env == nil {
		return nil, false
	}
	defer env.Close()
	data := env.Open()
	defer data.Close()
	return m.dockerDNSArgs(), bytes.Contains(data.Data, []byte("SERVICE_DNS="+addr+"\n"))
}
