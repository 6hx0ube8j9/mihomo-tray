package core

import (
	"bytes"
	"errors"
	"io"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"mihomo-tray/internal/domain"
)

const yamlHeader = "# Auto-generated config. DO NOT EDIT.\n\n"

var utf8BOM = []byte{0xEF, 0xBB, 0xBF}

type ComposeResult struct {
	YAML      []byte
	TunDevice string
}

type ConfigError struct {
	Msg string
}

func (e *ConfigError) Error() string { return e.Msg }

func cleanYAMLErr(err error) error {
	if err == nil {
		return nil
	}
	return &ConfigError{Msg: strings.TrimPrefix(err.Error(), "yaml: ")}
}

func parseSingleYAMLMapping(sourceYAML []byte) (*yaml.Node, *yaml.Node, error) {
	trimmed := bytes.TrimPrefix(sourceYAML, utf8BOM)
	if len(bytes.TrimSpace(trimmed)) == 0 {
		return nil, nil, nil
	}

	var root yaml.Node
	dec := yaml.NewDecoder(bytes.NewReader(trimmed))
	if err := dec.Decode(&root); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, nil, nil
		}
		return nil, nil, cleanYAMLErr(err)
	}

	var extra yaml.Node
	if err := dec.Decode(&extra); err == nil {
		return nil, nil, &ConfigError{Msg: "配置文件包含多个 YAML 文档"}
	} else if !errors.Is(err, io.EOF) {
		return nil, nil, cleanYAMLErr(err)
	}

	if len(root.Content) == 0 {
		return nil, nil, nil
	}

	rootMap := root.Content[0]
	if rootMap.Kind != yaml.MappingNode {
		return nil, nil, &ConfigError{Msg: "配置文件格式无效"}
	}

	return &root, rootMap, nil
}

func ValidateProfileStatic(sourceYAML []byte) error {
	_, rootMap, err := parseSingleYAMLMapping(sourceYAML)
	if err != nil {
		return err
	}
	if rootMap == nil || len(rootMap.Content) == 0 {
		return &ConfigError{Msg: "配置文件内容为空"}
	}

	if findKey(rootMap, "proxies") == nil && findKey(rootMap, "proxy-providers") == nil {
		return &ConfigError{Msg: "配置文件缺少 proxies 或 proxy-providers 字段"}
	}

	return nil
}

func ComposeRuntimeYAML(cfg domain.TrayConfig, sourceYAML []byte) (*ComposeResult, error) {
	root, rootMap, err := parseSingleYAMLMapping(sourceYAML)
	if err != nil {
		return nil, err
	}

	if root == nil || rootMap == nil {
		rootMap = &yaml.Node{Kind: yaml.MappingNode}
		root = &yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{rootMap}}
	}

	deleteKeys(rootMap, "redir-port", "tproxy-port")

	var topNodes []*yaml.Node

	putTop := func(key string, val any) {
		deleteKeys(rootMap, key)
		k, v := encodeKV(key, val)
		topNodes = append(topNodes, k, v)
	}

	putPort := func(key string, port int) {
		if port > 0 {
			putTop(key, port)
		} else {
			deleteKeys(rootMap, key)
		}
	}

	if cfg.Config.Mode != "" {
		putTop("mode", cfg.Config.Mode)
	}
	if cfg.Config.LogLevel != "" {
		putTop("log-level", cfg.Config.LogLevel)
	}
	putTop("allow-lan", cfg.Config.AllowLan)
	putTop("unified-delay", cfg.Config.UnifiedDelay)

	putTop("geo-auto-update", cfg.Config.GeoAutoUpdate)
	if cfg.Config.GeoUpdateInterval > 0 {
		putTop("geo-update-interval", cfg.Config.GeoUpdateInterval)
	}
	if geoxNode := buildGeoXURLNode(cfg.Config.GeoXURL); geoxNode != nil {
		putTop("geox-url", geoxNode)
	}

	putPort("mixed-port", cfg.Config.MixedPort)
	putPort("port", cfg.Config.Port)
	putPort("socks-port", cfg.Config.SocksPort)

	if cfg.Config.ExternalController != "" {
		putTop("external-controller", cfg.Config.ExternalController)
	}

	putTop("external-controller-pipe", domain.IPCNamedPipe)
	putTop("secret", cfg.Config.Secret)

	if cfg.Config.ExternalUI != "" {
		putTop("external-ui", cfg.Config.ExternalUI)
	}

	if cfg.Config.ExternalUIURL != "" {
		putTop("external-ui-url", cfg.Config.ExternalUIURL)
	} else {
		deleteKeys(rootMap, "external-ui-url")
	}

	if cfg.Config.ExternalUIName != "" {
		putTop("external-ui-name", cfg.Config.ExternalUIName)
	}

	putTop("external-controller-cors", buildCORSNode(cfg.Config.ExternalControllerCors))

	tunDevice, tunTopNodes := patchTunNode(rootMap, cfg.Config.Tun.Enable)
	if len(tunTopNodes) > 0 {
		topNodes = append(topNodes, tunTopNodes...)
	}

	rootMap.Content = append(topNodes, rootMap.Content...)
	clearComments(root)

	outBytes, err := yaml.Marshal(root)
	if err != nil {
		return nil, err
	}

	finalYAML := append([]byte(yamlHeader), outBytes...)

	return &ComposeResult{
		YAML:      finalYAML,
		TunDevice: tunDevice,
	}, nil
}

func encodeKV(key string, val any) (*yaml.Node, *yaml.Node) {
	k := &yaml.Node{Kind: yaml.ScalarNode, Value: key}
	if node, ok := val.(*yaml.Node); ok {
		return k, node
	}
	var v yaml.Node
	_ = v.Encode(val)
	return k, &v
}

func buildGeoXURLNode(geox domain.GeoXURLConfig) *yaml.Node {
	node := &yaml.Node{Kind: yaml.MappingNode}
	appendPair := func(key, val string) {
		if val == "" {
			return
		}
		k, v := encodeKV(key, val)
		node.Content = append(node.Content, k, v)
	}

	appendPair("mmdb", geox.MMDB)
	appendPair("asn", geox.ASN)
	appendPair("geoip", geox.GeoIP)
	appendPair("geosite", geox.GeoSite)

	if len(node.Content) == 0 {
		return nil
	}
	return node
}

func buildCORSNode(cors domain.CorsConfig) *yaml.Node {
	k1, v1 := encodeKV("allow-private-network", cors.AllowPrivateNetwork)
	k2, v2 := encodeKV("allow-origins", cors.AllowOrigins)
	return &yaml.Node{
		Kind:    yaml.MappingNode,
		Content: []*yaml.Node{k1, v1, k2, v2},
	}
}

func patchTunNode(rootMap *yaml.Node, enable bool) (tunDevice string, extraTop []*yaml.Node) {
	lastIdx := -1
	for i := 0; i < len(rootMap.Content); i += 2 {
		if rootMap.Content[i].Value == "tun" {
			lastIdx = i
		}
	}

	ek, ev := encodeKV("enable", enable)

	if lastIdx >= 0 && rootMap.Content[lastIdx+1].Kind == yaml.MappingNode {
		tunV := rootMap.Content[lastIdx+1]
		out := rootMap.Content[:0]
		for i := 0; i < len(rootMap.Content); i += 2 {
			if rootMap.Content[i].Value == "tun" && i != lastIdx {
				continue
			}
			out = append(out, rootMap.Content[i], rootMap.Content[i+1])
		}
		clear(rootMap.Content[len(out):])
		rootMap.Content = out

		tunDevice = strings.TrimSpace(getString(tunV, "device"))
		if tunDevice == "" {
			tunDevice = domain.DefaultTunDevice
		}

		deleteKeys(tunV, "enable")
		tunV.Content = append([]*yaml.Node{ek, ev}, tunV.Content...)
		return tunDevice, nil
	}

	deleteKeys(rootMap, "tun")

	tunK, tunV := encodeKV("tun", &yaml.Node{
		Kind:    yaml.MappingNode,
		Content: []*yaml.Node{ek, ev},
	})
	return domain.DefaultTunDevice, []*yaml.Node{tunK, tunV}
}

func deleteKeys(node *yaml.Node, keys ...string) {
	if node == nil || node.Kind != yaml.MappingNode || len(keys) == 0 {
		return
	}
	out := node.Content[:0]
	for i := 0; i < len(node.Content); i += 2 {
		if slices.Contains(keys, node.Content[i].Value) {
			continue
		}
		out = append(out, node.Content[i], node.Content[i+1])
	}
	clear(node.Content[len(out):])
	node.Content = out
}

func clearComments(node *yaml.Node) {
	if node == nil {
		return
	}
	node.HeadComment = ""
	node.LineComment = ""
	node.FootComment = ""
	for _, child := range node.Content {
		clearComments(child)
	}
}

func findKey(node *yaml.Node, key string) *yaml.Node {
	if node == nil || node.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i < len(node.Content); i += 2 {
		if node.Content[i].Value == key {
			return node.Content[i+1]
		}
	}
	return nil
}

func getString(node *yaml.Node, key string) string {
	if v := findKey(node, key); v != nil && v.Kind == yaml.ScalarNode {
		return v.Value
	}
	return ""
}
