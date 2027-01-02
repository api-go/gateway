package gateway

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/api-go/cast"
	"github.com/api-go/file"
)

func (m *Manager) deploymentRedisKey(suffix string) string {
	return m.config.Prefix + ":deployment:" + suffix
}

func deploymentPeerClient() *http.Client {
	protocols := new(http.Protocols)
	protocols.SetUnencryptedHTTP2(true)
	return &http.Client{
		Transport:     &http.Transport{Protocols: protocols, MaxIdleConns: 32, IdleConnTimeout: time.Minute},
		Timeout:       20 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func (m *Manager) syncDeploymentChunk(ctx context.Context, client *http.Client, digest string) error {
	f, err := file.Open(m.deploymentChunkPath(digest))
	if err == nil {
		return f.Close()
	}
	holders := m.rd.Do("SMEMBERS", m.deploymentRedisKey("chunk:"+digest))
	if holders.Error != nil {
		return holders.Error
	}
	for _, id := range holders.Strings() {
		if id == m.config.NodeID || ctx.Err() != nil {
			continue
		}
		address := m.rd.Do("GET", m.deploymentRedisKey("peer:"+id)).String()
		host, _, err := net.SplitHostPort(address)
		ip := net.ParseIP(host)
		if err != nil || ip == nil || !deploymentLANAddress(ip, nil) {
			continue
		}
		target := url.URL{Scheme: "http", Host: address, Path: deploymentChunkRoute + digest}
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
		if err != nil {
			return err
		}
		token, err := m.seal([]byte(m.config.Prefix + "\n" + id + "\n" +
			cast.String(time.Now().Unix()) + "\nGET " + target.RequestURI()))
		if err != nil {
			return err
		}
		request.Header.Set("X-Gateway-Peer", token)
		response, err := client.Do(request)
		if err != nil {
			continue
		}
		if response.StatusCode == http.StatusOK && response.ProtoMajor == 2 {
			_, err = m.storeDeploymentChunk(digest, response.Body)
		} else {
			err = fmt.Errorf("deployment peer returned %d", response.StatusCode)
		}
		_ = response.Body.Close()
		if err == nil {
			return nil
		}
	}
	return errors.New("deployment chunk has no reachable replica")
}

const queueDeploymentVersion = `
local current = redis.call('GET', KEYS[1])
if current then
  if current == ARGV[2] then return 1 end
  return 0
end
redis.call('SET', KEYS[1], ARGV[2])
redis.call('RPUSH', KEYS[2], ARGV[1])
redis.call('SET', KEYS[4], math.floor(math.max(1, redis.call('SCARD', KEYS[3])) / 2) + 1)
redis.call('PUBLISH', KEYS[5], ARGV[1])
return 1`

func (m *Manager) queueDeploymentVersion(version deploymentVersion) error {
	raw, err := cast.ToJSONBytes(version)
	if err != nil {
		return err
	}
	id := version.App + "/" + version.Tag
	result := m.rd.Do("EVAL", queueDeploymentVersion, 5,
		m.deploymentRedisKey("version:"+id), m.deploymentRedisKey("versions"),
		m.deploymentRedisKey("members"), m.deploymentRedisKey("required:"+id),
		m.deploymentRedisKey("notify"), id, string(raw))
	if result.Error != nil {
		return result.Error
	}
	if !result.Bool() {
		return errors.New("deployment tag already exists")
	}
	return nil
}

func (m *Manager) syncDeploymentVersions(ctx context.Context, client *http.Client) error {
	// Baselines precede deltas. A concurrent removal can shift a batch; the next pass retries it.
	count := m.rd.Do("LLEN", m.deploymentRedisKey("versions"))
	if count.Error != nil {
		return count.Error
	}
	for start := 0; start < count.Int(); start += 32 {
		batch := m.rd.Do("LRANGE", m.deploymentRedisKey("versions"), start, start+31)
		if batch.Error != nil {
			return batch.Error
		}
		for _, id := range batch.Strings() {
			if err := ctx.Err(); err != nil {
				return err
			}
			readyKey := m.deploymentRedisKey("ready:" + id)
			if m.rd.Do("SISMEMBER", readyKey, m.config.NodeID).Bool() {
				app, tag, _ := strings.Cut(id, "/")
				dir, err := file.Open(m.deploymentVersionDir(app, tag))
				if err == nil {
					_ = dir.Close()
					continue
				}
				if err := m.rd.Do("SREM", readyKey, m.config.NodeID).Error; err != nil {
					return err
				}
			}
			raw := m.rd.Do("GET", m.deploymentRedisKey("version:"+id))
			if raw.Error != nil {
				return raw.Error
			}
			version, err := cast.FromJSON[deploymentVersion](raw.String())
			if err != nil || version.validate() != nil {
				continue
			}
			if m.syncDeploymentVersion(ctx, client, version) == nil {
				// A peer may have retired this version while we downloaded it.
				result := m.rd.Do("EVAL", `if redis.call('GET',KEYS[1]) ~= ARGV[1] then return 0 end
 return redis.call('SADD',KEYS[2],ARGV[2])`, 2, m.deploymentRedisKey("version:"+id), readyKey, raw.String(), m.config.NodeID)
				if result.Error != nil {
					return result.Error
				}
			}
		}
	}
	return nil
}

func (m *Manager) syncDeploymentVersion(ctx context.Context, client *http.Client, version deploymentVersion) error {
	for _, chunk := range version.Chunks {
		if err := m.syncDeploymentChunk(ctx, client, chunk); err != nil {
			return err
		}
	}
	dir, err := file.Open(m.deploymentVersionDir(version.App, version.Tag))
	if err == nil {
		_ = dir.Close()
		missing, err := m.deploymentMissingFiles(deploymentVersion{App: version.App, Base: version.Tag, Files: version.Files})
		if err == nil && len(missing) == 0 {
			return nil
		}
		return errors.New("local version does not match the deployment manifest")
	}
	return m.assembleDeploymentVersion(version)
}
