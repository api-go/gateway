package gateway

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"regexp"
	"strings"
	"time"
)

// Probe outside the deployment lock. A concurrent publish must invalidate
// the check, including when changeDeployments retries a Redis CAS.
func (m *Manager) deleteDeploymentApp(ctx context.Context, query url.Values) error {
	id := query.Get("id")
	if !deploymentNameValid(id) {
		return errors.New("无效的应用标识")
	}
	state, _, err := m.loadDeployments()
	if err != nil {
		return err
	}
	app, exists := state.Apps[id]
	if !exists {
		return nil
	}
	release := state.Releases[id]
	if query.Has("revision") && query.Get("revision") != release.App.Revision {
		return errDeploymentStateConflict
	}
	if release.ScalePending != nil || (release.App.Revision != "" && !release.Done && release.Error == "") {
		return errors.New("发布或扩缩容尚未完成，请稍后刷新重试")
	}
	stopped := app.Replicas == 0 && len(release.Nodes)+len(release.Previous)+len(release.Retired) == 0
	if !stopped {
		if release.Error == "" || release.App.ID != id || release.App.Revision == "" || query.Get("revision") != release.App.Revision {
			return errors.New("请先将最少和最多实例数均设为 0，保存并发布，等待实例停止后再删除")
		}
		if err := m.checkFailedDeploymentStopped(ctx, state, release); err != nil {
			return err
		}
	}
	return m.changeDeployments(func(latest *deploymentState) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !reflect.DeepEqual(latest.Apps[id], app) || !reflect.DeepEqual(latest.Releases[id], release) {
			return errDeploymentStateConflict
		}
		delete(latest.Apps, id)
		delete(latest.Releases, id)
		latest.retireTags(id, append(latest.ReleaseHistory[id], release), time.Now())
		delete(latest.ReleaseHistory, id)
		delete(latest.ServiceRoots, id)
		return nil
	})
}

// Only inspect this application's containers, never the shared Discover name.
// Include stopped containers and rollback copies so none become unmanaged.
func (m *Manager) checkFailedDeploymentStopped(ctx context.Context, state deploymentState, release deploymentRelease) error {
	id := release.App.ID
	if release.App.Image == "process" {
		return errors.New("请先将本机进程缩容至 0 并发布")
	}
	byNode := map[string][]deploymentNode{}
	for _, group := range [][]deploymentNode{release.Nodes, release.Previous, release.Retired} {
		for _, node := range group {
			current, ok := state.Nodes[node.ID]
			if !ok || node.localProcess() || node.Address == "" || node.Address != current.Address || node.Fingerprint != current.Fingerprint {
				return fmt.Errorf("无法核实节点 %s 的实例状态，未删除服务", node.ID)
			}
			byNode[node.ID] = append(byNode[node.ID], node)
		}
	}
	if len(byNode) == 0 {
		return errors.New("无法确认失败发布的部署节点，请先缩容至 0 并发布")
	}
	signer, err := m.deploymentSigner(state)
	if err != nil {
		return errors.New("无法读取节点连接凭据，未删除服务")
	}
	for nodeID, nodes := range byNode {
		cmd := "docker ps -aq --filter " + deploymentQuote("label=gateway.app="+id) + " && docker ps -aq"
		for _, node := range nodes {
			name := regexp.QuoteMeta(deploymentContainerName(id, node))
			cmd += " --filter " + deploymentQuote("name=^/"+name+"(-previous)?$")
		}
		result, err := collectDeploymentResources(ctx, state.Nodes[nodeID], signer, cmd)
		if err != nil {
			return fmt.Errorf("无法检查节点 %s 的容器，未删除服务", nodeID)
		}
		if strings.TrimSpace(result) != "" {
			return fmt.Errorf("节点 %s 仍有该服务的容器，请先缩容至 0 并发布，等待清理完成", nodeID)
		}
	}
	return nil
}
