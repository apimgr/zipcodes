package swagger

func publicDataSchemas() map[string]interface{} {
	stringSchema := func() map[string]interface{} { return map[string]interface{}{"type": "string"} }
	booleanSchema := func() map[string]interface{} { return map[string]interface{}{"type": "boolean"} }
	integerSchema := func() map[string]interface{} { return map[string]interface{}{"type": "integer", "format": "int64"} }
	object := func(properties map[string]interface{}) map[string]interface{} {
		return map[string]interface{}{"type": "object", "properties": properties, "additionalProperties": false}
	}
	array := func(items interface{}) map[string]interface{} {
		return map[string]interface{}{"type": "array", "items": items}
	}
	ref := func(name string) map[string]interface{} { return schemaReference(name) }
	mapOf := func(value interface{}) map[string]interface{} {
		return map[string]interface{}{"type": "object", "additionalProperties": value}
	}
	data := map[string]interface{}{
		"APIRootData": object(map[string]interface{}{
			"name": stringSchema(), "version": stringSchema(), "api_version": stringSchema(),
			"base_url": stringSchema(), "links": ref("APIRootLinks"),
		}),
		"APIRootLinks": object(map[string]interface{}{
			"about": stringSchema(), "health": stringSchema(), "openapi": stringSchema(), "graphql": stringSchema(),
			"zipcodes": stringSchema(), "geoip": stringSchema(), "discovery": stringSchema(),
		}),
		"AutoDiscoverData": object(map[string]interface{}{
			"name": stringSchema(), "version": stringSchema(),
			"api": ref("AutoDiscoverAPI"), "urls": array(stringSchema()),
			"cli_versions": mapOf(stringSchema()), "cli_min_version": stringSchema(),
			"onion": stringSchema(), "i2p": stringSchema(),
		}),
		"AutoDiscoverAPI": object(map[string]interface{}{"current_version": stringSchema()}),
		"HelpData": object(map[string]interface{}{
			"title": stringSchema(), "content": stringSchema(), "format": stringSchema(),
			"pages": array(ref("HelpPage")),
		}),
		"HelpPage":         object(map[string]interface{}{"title": stringSchema(), "path": stringSchema()}),
		"AutocompleteData": object(map[string]interface{}{"suggestions": array(stringSchema())}),
		"NearbyData":       array(ref("NearbyZipcode")),
		"NearbyZipcode":    object(map[string]interface{}{"zipcode": ref("Zipcode"), "distance_miles": map[string]interface{}{"type": "number", "format": "double"}}),
		"StatsData": object(map[string]interface{}{
			"total_zipcodes": integerSchema(), "total_cities": integerSchema(), "total_states": integerSchema(),
		}),
		"SearchPageData": object(map[string]interface{}{
			"results": array(ref("Zipcode")), "nearby": array(ref("NearbyZipcode")),
			"count": integerSchema(), "stats": ref("StatsData"),
		}),
		"MCPHelpData": object(map[string]interface{}{
			"enabled": booleanSchema(), "url": map[string]interface{}{"type": "string", "format": "uri"},
			"aliases": array(map[string]interface{}{"type": "string", "format": "uri"}),
			"auth":    ref("MCPHelpAuth"), "scope_note": stringSchema(),
			"tools": array(ref("MCPHelpTool")), "project": stringSchema(),
		}),
		"MCPHelpAuth": object(map[string]interface{}{"scheme": stringSchema()}),
		"MCPHelpTool": object(map[string]interface{}{"name": stringSchema(), "description": stringSchema()}),
		"PrivacyData": object(map[string]interface{}{
			"summary": ref("PrivacySummary"), "cookies": ref("PrivacyCookies"), "data": ref("PrivacyDataDetails"),
			"tracking": ref("PrivacyTracking"), "retention": ref("PrivacyRetention"),
			"third_party": ref("PrivacyThirdParty"), "ccpa": ref("PrivacyCCPA"), "content": ref("PrivacyContent"),
		}),
		"PrivacySummary": object(map[string]interface{}{
			"data_stored_on_server": booleanSchema(), "data_sold": booleanSchema(), "user_control": booleanSchema(),
		}),
		"PrivacyCookies": object(map[string]interface{}{
			"essential": ref("PrivacyCookie"), "preferences": ref("PrivacyCookie"), "analytics": ref("PrivacyCookie"),
		}),
		"PrivacyCookie": object(map[string]interface{}{"enabled": booleanSchema(), "description": stringSchema()}),
		"PrivacyDataDetails": object(map[string]interface{}{
			"sold": booleanSchema(), "stored_on_server": booleanSchema(), "sharing": array(ref("PrivacySharing")),
		}),
		"PrivacySharing":  object(map[string]interface{}{"condition": stringSchema(), "when": stringSchema(), "data": stringSchema()}),
		"PrivacyTracking": object(map[string]interface{}{"enabled": booleanSchema(), "type": stringSchema(), "type_name": stringSchema()}),
		"PrivacyRetention": object(map[string]interface{}{
			"period": stringSchema(), "export_available": booleanSchema(), "deletion_available": booleanSchema(),
		}),
		"PrivacyThirdParty": object(map[string]interface{}{"services": array(ref("PrivacyService"))}),
		"PrivacyService": object(map[string]interface{}{
			"name": stringSchema(), "purpose": stringSchema(), "data_sent": stringSchema(), "policy_url": stringSchema(),
		}),
		"PrivacyCCPA": object(map[string]interface{}{
			"applicable": booleanSchema(), "opt_out_url": stringSchema(), "user_opted_out": booleanSchema(),
		}),
		"PrivacyContent": object(map[string]interface{}{"consent_message": stringSchema(), "data_usage": stringSchema()}),
		"SecurityData": object(map[string]interface{}{
			"contacts": array(ref("SecurityContact")), "expires": stringSchema(), "pgp": ref("SecurityPGP"),
			"policy_url": stringSchema(), "thanks_url": stringSchema(), "report_url": stringSchema(), "security_txt_url": stringSchema(),
		}),
		"SecurityContact": object(map[string]interface{}{"type": stringSchema(), "value": stringSchema()}),
		"SecurityPGP": object(map[string]interface{}{
			"available": booleanSchema(), "url": map[string]interface{}{"type": "string", "format": "uri", "nullable": true},
			"fingerprint": map[string]interface{}{"type": "string", "nullable": true},
		}),
		"SecurityPolicyData": object(map[string]interface{}{
			"policy": stringSchema(), "scope": stringSchema(), "coordinated_disclosure": stringSchema(), "safe_harbor": stringSchema(),
		}),
		"SecurityThanksData":  object(map[string]interface{}{"entries": array(ref("SecurityThanksEntry"))}),
		"SecurityThanksEntry": object(map[string]interface{}{"credit": stringSchema(), "date": stringSchema(), "severity": stringSchema()}),
		"TermsData":           object(map[string]interface{}{"title": stringSchema(), "content": stringSchema(), "format": stringSchema()}),
		"HealthData": map[string]interface{}{
			"type": "object",
			"properties": map[string]interface{}{
				"project": ref("HealthProject"), "status": stringSchema(), "pending_restart": booleanSchema(),
				"restart_reason": array(stringSchema()), "maintenance": ref("HealthMaintenance"),
				"version": stringSchema(), "go_version": stringSchema(), "build": ref("HealthBuild"),
				"uptime": stringSchema(), "mode": stringSchema(), "db_type": stringSchema(), "db_locality": stringSchema(),
				"timestamp": map[string]interface{}{"type": "string", "format": "date-time"}, "features": ref("HealthFeatures"),
				"checks": mapOf(stringSchema()), "stats": mapOf(map[string]interface{}{"type": "number", "format": "double"}),
			},
			"additionalProperties": false,
		},
		"HealthProject": object(map[string]interface{}{"name": stringSchema(), "tagline": stringSchema(), "description": stringSchema()}),
		"HealthBuild":   object(map[string]interface{}{"commit": stringSchema(), "date": stringSchema()}),
		"HealthMaintenance": object(map[string]interface{}{
			"reason": stringSchema(), "message": stringSchema(), "since": stringSchema(), "self_healing": ref("HealthSelfHealing"),
		}),
		"HealthSelfHealing": object(map[string]interface{}{
			"enabled": booleanSchema(), "exhausted": booleanSchema(), "attempts": map[string]interface{}{"type": "integer"},
			"last_attempt": map[string]interface{}{"type": "string", "format": "date-time", "nullable": true},
			"next_attempt": map[string]interface{}{"type": "string", "format": "date-time", "nullable": true},
		}),
		"HealthFeatures": object(map[string]interface{}{
			"tor": ref("HealthTor"), "i2p": ref("HealthI2P"), "geoip": stringSchema(),
			"cache": ref("HealthCache"), "zipcodes": booleanSchema(),
		}),
		"HealthTor": object(map[string]interface{}{
			"enabled": booleanSchema(), "running": booleanSchema(), "state": stringSchema(), "status": stringSchema(), "hostname": stringSchema(),
		}),
		"HealthI2P": object(map[string]interface{}{
			"enabled": booleanSchema(), "running": booleanSchema(), "state": stringSchema(), "status": stringSchema(), "hostname": stringSchema(), "provider": stringSchema(),
		}),
		"HealthCache": object(map[string]interface{}{"fallback": booleanSchema()}),
	}
	for name, responseName := range map[string]string{
		"APIRootData":      "APIRootResponse",
		"AutoDiscoverData": "AutoDiscoverResponse", "HelpData": "HelpResponse",
		"MCPHelpData": "MCPHelpResponse", "PrivacyData": "PrivacyResponse",
		"SecurityData": "SecurityResponse", "SecurityPolicyData": "SecurityPolicyResponse",
		"SecurityThanksData": "SecurityThanksResponse", "TermsData": "TermsResponse",
		"AutocompleteData": "AutocompleteResponse", "NearbyData": "NearbyResponse", "StatsData": "StatsResponse",
		"SearchPageData": "SearchPageResponse",
	} {
		data[responseName] = successEnvelope(ref(name))
	}
	return data
}

func successEnvelope(data interface{}) map[string]interface{} {
	return map[string]interface{}{
		"type": "object", "required": []string{"ok", "data"},
		"properties": map[string]interface{}{
			"ok":   map[string]interface{}{"type": "boolean", "enum": []bool{true}},
			"data": data,
		},
		"additionalProperties": false,
	}
}
