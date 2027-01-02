package protocol

// xrayInboundSchema assembles the JSON Schema shared by Xray-native drivers.
// extraProperties, extraRules and extraSettings are JSON fragments that start with a comma, or
// are empty. ValidateInbound remains authoritative: rules that JSON Schema
// cannot express, such as key pairs matching, are only checked there.
func xrayInboundSchema(title, extraProperties, extraRules, extraSettings string) []byte {
	return []byte(`{
  "$schema": "https://json-schema.org/draft/2020-12/schema",
  "title": "` + title + `",
  "type": "object",
  "required": ["tag", "listen_port", "network", "security"],
  "properties": {
    "tag": {"type": "string", "title": "Tag", "minLength": 1},
    "listen_port": {"type": "integer", "title": "Listen port", "minimum": 1, "maximum": 65535},
    "network": {"type": "string", "title": "Transport", "enum": ["tcp", "raw", "xhttp", "ws", "grpc", "httpupgrade", "kcp"], "default": "tcp"},
    "security": {"type": "string", "title": "Security", "enum": ["reality", "tls", "none"], "default": "reality"},
    "transport_params": {
      "type": "object",
      "title": "Transport parameters",
      "additionalProperties": false,
      "properties": {
        "server": {
          "type": "object",
          "additionalProperties": false,
          "properties": {
            "host": {"type": "string", "title": "HTTP host"},
            "path": {"type": "string", "title": "HTTP path", "default": "/"},
            "mode": {"type": "string", "title": "XHTTP mode", "enum": ["", "stream-one"], "default": "stream-one"},
            "xPaddingBytes": {"$ref": "#/$defs/range"},
            "noSSEHeader": {"type": "boolean", "default": false},
            "scMaxEachPostBytes": {"$ref": "#/$defs/range"},
            "service_name": {
              "type": "string", "title": "gRPC service name",
              "description": "Required for gRPC. A random name keeps scanners from finding the inbound",
              "pattern": "^[A-Za-z0-9._~-]{1,128}$"
            },
            "multi_mode": {"type": "boolean", "title": "gRPC multi mode", "default": false},
            "authority": {"type": "string", "title": "gRPC authority", "description": "Host name that clients send; empty means the server name"},
            "mtu": {"type": "integer", "title": "mKCP MTU", "minimum": 576, "maximum": 1460, "default": 1350},
            "tti": {"type": "integer", "title": "mKCP TTI (ms)", "minimum": 10, "maximum": 100, "default": 50},
            "uplink_capacity": {
              "type": "integer", "title": "mKCP uplink capacity (MB/s)",
              "description": "Each side uses it as its own sending bandwidth",
              "minimum": 0, "maximum": 1000, "default": 5
            },
            "downlink_capacity": {"type": "integer", "title": "mKCP downlink capacity (MB/s)", "minimum": 0, "maximum": 1000, "default": 20},
            "congestion": {"type": "boolean", "title": "mKCP congestion control", "default": false},
            "header_type": {
              "type": "string", "title": "mKCP header type",
              "description": "Traffic that the packets imitate. Xray 26 and later may refuse anything but none",
              "enum": ["none", "srtp", "utp", "wechat-video", "dtls", "wireguard", "dns"], "default": "none"
            },
            "seed": {
              "type": "string", "title": "mKCP seed", "writeOnly": true,
              "description": "Obfuscation password shared with clients. Xray 26 and later may refuse it; leave it empty there"
            }
          }
        },
        "client": {
          "type": "object",
          "additionalProperties": false,
          "not": {"required": ["xmux", "extra"], "properties": {"extra": {"required": ["xmux"]}}},
          "properties": {
            "xPaddingBytes": {"$ref": "#/$defs/range"},
            "xmux": {"$ref": "#/$defs/xmux"},
            "extra": {
              "type": "object",
              "additionalProperties": false,
              "properties": {"xmux": {"$ref": "#/$defs/xmux"}}
            }
          }
        }
      }
    },
    "reality_target": {"type": "string", "title": "Reality target", "description": "host:port of the camouflage site"},
    "reality_xver": {"type": "integer", "title": "PROXY protocol version", "minimum": 0, "maximum": 2, "default": 0},
    "reality_private_key": {"type": "string", "title": "Reality private key", "writeOnly": true},
    "reality_public_key": {"type": "string", "title": "Reality public key"},
    "reality_short_ids": {
      "type": "array",
      "title": "Reality short IDs",
      "items": {"type": "string", "pattern": "^([0-9a-fA-F]{2}){0,8}$"}
    },
    "reality_fingerprint": {
      "type": "string",
      "title": "Client TLS fingerprint",
      "enum": ["", "chrome", "firefox", "safari", "ios", "android", "edge", "360", "qq", "random", "randomized"],
      "default": "firefox"
    },
    "reality_spider_x": {
      "type": "string",
      "title": "Reality SpiderX path",
      "description": "First path that clients request from the camouflage site",
      "pattern": "^/[^#\\s]*$"
    },
    "reality_mldsa65_seed": {
      "type": "string",
      "title": "Reality ML-DSA-65 seed (server)",
      "description": "Adds a post-quantum signature to the certificate. The certificate of the target must be longer than 3500 bytes",
      "writeOnly": true,
      "pattern": "^([A-Za-z0-9_-]{43})?$"
    },
    "reality_mldsa65_verify": {
      "type": "string",
      "title": "Reality ML-DSA-65 verify key (client)",
      "description": "With it, clients refuse a server without a valid signature",
      "maxLength": 2603,
      "pattern": "^[A-Za-z0-9_-]*$"
    },
    "sniffing": {
      "type": "object",
      "title": "Sniffing",
      "additionalProperties": false,
      "properties": {
        "enabled": {"type": "boolean", "title": "Enabled", "default": false},
        "dest_override": {
          "type": "array",
          "title": "Protocols",
          "items": {"type": "string", "enum": ["http", "tls", "quic", "fakedns", "fakedns+others"]}
        },
        "metadata_only": {
          "type": "boolean", "title": "Metadata only", "default": false,
          "description": "Never waits for payload. Only FakeDNS can find domains this way"
        },
        "route_only": {
          "type": "boolean", "title": "Routing only", "default": false,
          "description": "Uses the domain for routing, but connects to the original IP address"
        },
        "domains_excluded": {
          "type": "array", "title": "Excluded domains",
          "description": "Connections to them keep the original address. A domain, or regexp: with a pattern",
          "items": {"type": "string", "minLength": 1}
        }
      }
    },
    "sni_pool": {
      "type": "array",
      "title": "SNI pool",
      "description": "Exact server names, without wildcards",
      "items": {"$ref": "#/$defs/fqdn"}
    },
    "settings": {
      "type": "object",
      "title": "TLS settings",
      "additionalProperties": false,
      "properties": {
        "certificates": {
          "type": "array",
          "title": "Certificates",
          "items": {
            "type": "object",
            "additionalProperties": false,
            "required": ["certificate_file", "key_file"],
            "properties": {
              "certificate_file": {"type": "string", "title": "Certificate file on the node", "pattern": "^/"},
              "key_file": {"type": "string", "title": "Key file on the node", "pattern": "^/"}
            }
          }
        }` + extraSettings + `
      }
    }` + extraProperties + `
  },
  "allOf": [
    {
      "if": {"required": ["security"], "properties": {"security": {"const": "reality"}}},
      "then": {
        "required": ["reality_target", "reality_private_key", "reality_public_key", "reality_short_ids", "sni_pool"],
        "properties": {
          "network": {"enum": ["tcp", "raw", "xhttp", "grpc"]},
          "reality_target": {"minLength": 1},
          "reality_private_key": {"pattern": "^[A-Za-z0-9_-]{43}$"},
          "reality_public_key": {"pattern": "^[A-Za-z0-9_-]{43}$"},
          "reality_short_ids": {"minItems": 1},
          "sni_pool": {"minItems": 1}
        }
      }
    },
    {
      "if": {"required": ["security"], "properties": {"security": {"const": "tls"}}},
      "then": {
        "required": ["settings"],
        "properties": {
          "settings": {"required": ["certificates"], "properties": {"certificates": {"minItems": 1}}}
        }
      }
    },
    {
      "if": {"required": ["security"], "properties": {"security": {"const": "none"}}},
      "then": {"properties": {"sni_pool": {"maxItems": 0}}}
    },
    {
      "if": {"required": ["network"], "properties": {"network": {"enum": ["ws", "httpupgrade"]}}},
      "then": {"properties": {"security": {"enum": ["tls", "none"]}, "sni_pool": {"maxItems": 0}}}
    },
    {
      "if": {"required": ["network"], "properties": {"network": {"const": "kcp"}}},
      "then": {"properties": {"security": {"enum": ["tls", "none"]}}}
    },
    {
      "if": {"required": ["network"], "properties": {"network": {"const": "grpc"}}},
      "then": {
        "required": ["transport_params"],
        "properties": {"transport_params": {"required": ["server"], "properties": {"server": {"required": ["service_name"]}}}}
      }
    }` + extraRules + `
  ],
  "$defs": {
    "fqdn": {
      "type": "string",
      "maxLength": 253,
      "pattern": "^([A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?\\.)+[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$"
    },
    "range": {
      "description": "An integer, or a string from-to",
      "oneOf": [
        {"type": "integer", "minimum": 0},
        {"type": "string", "pattern": "^[0-9]+(-[0-9]+)?$"}
      ]
    },
    "xmux": {
      "type": "object",
      "additionalProperties": false,
      "not": {"required": ["maxConcurrency", "maxConnections"]},
      "properties": {
        "maxConcurrency": {"$ref": "#/$defs/range"},
        "maxConnections": {"$ref": "#/$defs/range"},
        "cMaxReuseTimes": {"$ref": "#/$defs/range"},
        "hMaxRequestTimes": {"$ref": "#/$defs/range"},
        "hMaxReusableSecs": {"$ref": "#/$defs/range"},
        "hKeepAlivePeriod": {"type": "integer"}
      }
    }
  }
}`)
}
