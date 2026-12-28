package graphql

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/apimgr/zipcodes/src/common/i18n"
	"github.com/apimgr/zipcodes/src/database"
	"github.com/apimgr/zipcodes/src/geoip"
	gql "github.com/graphql-go/graphql"
)

func NewSchema(store ZIPStore, language ...string) (gql.Schema, error) {
	lang := "en"
	if len(language) > 0 {
		lang = language[0]
	}
	zipType := gql.NewObject(gql.ObjectConfig{
		Name:        "Zipcode",
		Description: i18n.T(lang, "web.docs.graphql.schema.type", map[string]any{"name": "Zipcode"}),
		Fields: gql.Fields{
			"zip":       &gql.Field{Type: gql.String, Resolve: func(p gql.ResolveParams) (interface{}, error) { return p.Source.(database.Zipcode).Zip, nil }},
			"zipCode":   &gql.Field{Type: gql.Int, Resolve: func(p gql.ResolveParams) (interface{}, error) { return p.Source.(database.Zipcode).ZipCode, nil }},
			"city":      &gql.Field{Type: gql.String, Resolve: func(p gql.ResolveParams) (interface{}, error) { return p.Source.(database.Zipcode).City, nil }},
			"state":     &gql.Field{Type: gql.String, Resolve: func(p gql.ResolveParams) (interface{}, error) { return p.Source.(database.Zipcode).State, nil }},
			"stateFull": &gql.Field{Type: gql.String, Resolve: func(p gql.ResolveParams) (interface{}, error) { return p.Source.(database.Zipcode).StateFull, nil }},
			"county":    &gql.Field{Type: gql.String, Resolve: func(p gql.ResolveParams) (interface{}, error) { return p.Source.(database.Zipcode).County, nil }},
			"timezone":  &gql.Field{Type: gql.String, Resolve: func(p gql.ResolveParams) (interface{}, error) { return p.Source.(database.Zipcode).Timezone, nil }},
			"areaCodes": &gql.Field{Type: gql.NewList(gql.String), Resolve: func(p gql.ResolveParams) (interface{}, error) { return p.Source.(database.Zipcode).AreaCodes, nil }},
			"latitude": &gql.Field{Type: gql.Float, Resolve: func(p gql.ResolveParams) (interface{}, error) {
				return parseCoordinate(p.Source.(database.Zipcode).Latitude)
			}},
			"longitude": &gql.Field{Type: gql.Float, Resolve: func(p gql.ResolveParams) (interface{}, error) {
				return parseCoordinate(p.Source.(database.Zipcode).Longitude)
			}},
		},
	})
	nearbyType := gql.NewObject(gql.ObjectConfig{
		Name:        "NearbyZipcode",
		Description: i18n.T(lang, "web.docs.graphql.schema.type", map[string]any{"name": "NearbyZipcode"}),
		Fields: gql.Fields{
			"zipcode": &gql.Field{Type: zipType, Resolve: func(p gql.ResolveParams) (interface{}, error) { return p.Source.(database.NearbyZipcode).Zipcode, nil }},
			"distanceMiles": &gql.Field{Type: gql.Float, Resolve: func(p gql.ResolveParams) (interface{}, error) {
				return p.Source.(database.NearbyZipcode).DistanceMiles, nil
			}},
		},
	})
	statsType := gql.NewObject(gql.ObjectConfig{
		Name:        "Stats",
		Description: i18n.T(lang, "web.docs.graphql.schema.type", map[string]any{"name": "Stats"}),
		Fields: gql.Fields{
			"totalZipcodes": &gql.Field{Type: gql.Int, Resolve: func(p gql.ResolveParams) (interface{}, error) {
				return p.Source.(map[string]interface{})["total_zipcodes"], nil
			}},
			"totalCities": &gql.Field{Type: gql.Int, Resolve: func(p gql.ResolveParams) (interface{}, error) {
				return p.Source.(map[string]interface{})["total_cities"], nil
			}},
			"totalStates": &gql.Field{Type: gql.Int, Resolve: func(p gql.ResolveParams) (interface{}, error) {
				return p.Source.(map[string]interface{})["total_states"], nil
			}},
		},
	})
	searchPageDataType := gql.NewObject(gql.ObjectConfig{
		Name:        "SearchPageData",
		Description: i18n.T(lang, "web.docs.graphql.schema.type", map[string]any{"name": "SearchPageData"}),
		Fields: gql.Fields{
			"results": &gql.Field{Type: gql.NewList(zipType), Resolve: func(p gql.ResolveParams) (interface{}, error) { return p.Source.(SearchPageData).Results, nil }},
			"nearby":  &gql.Field{Type: gql.NewList(nearbyType), Resolve: func(p gql.ResolveParams) (interface{}, error) { return p.Source.(SearchPageData).Nearby, nil }},
			"count":   &gql.Field{Type: gql.Int, Resolve: func(p gql.ResolveParams) (interface{}, error) { return p.Source.(SearchPageData).Count, nil }},
			"stats":   &gql.Field{Type: statsType, Resolve: func(p gql.ResolveParams) (interface{}, error) { return p.Source.(SearchPageData).Stats, nil }},
		},
	})
	autocompleteType := gql.NewObject(gql.ObjectConfig{
		Name:        "AutocompleteData",
		Description: i18n.T(lang, "web.docs.graphql.schema.type", map[string]any{"name": "AutocompleteData"}),
		Fields: gql.Fields{
			"suggestions": &gql.Field{Type: gql.NewList(gql.String)},
		},
	})
	locationType := gql.NewObject(gql.ObjectConfig{
		Name:        "GeoIPLocation",
		Description: i18n.T(lang, "web.docs.graphql.schema.type", map[string]any{"name": "GeoIPLocation"}),
		Fields: gql.Fields{
			"ip":          &gql.Field{Type: gql.String, Resolve: func(p gql.ResolveParams) (interface{}, error) { return p.Source.(*geoip.Location).IP, nil }},
			"country":     &gql.Field{Type: gql.String, Resolve: func(p gql.ResolveParams) (interface{}, error) { return p.Source.(*geoip.Location).Country, nil }},
			"countryCode": &gql.Field{Type: gql.String, Resolve: func(p gql.ResolveParams) (interface{}, error) { return p.Source.(*geoip.Location).CountryCode, nil }},
			"city":        &gql.Field{Type: gql.String, Resolve: func(p gql.ResolveParams) (interface{}, error) { return p.Source.(*geoip.Location).City, nil }},
			"region":      &gql.Field{Type: gql.String, Resolve: func(p gql.ResolveParams) (interface{}, error) { return p.Source.(*geoip.Location).Region, nil }},
			"latitude":    &gql.Field{Type: gql.Float, Resolve: func(p gql.ResolveParams) (interface{}, error) { return p.Source.(*geoip.Location).Latitude, nil }},
			"longitude":   &gql.Field{Type: gql.Float, Resolve: func(p gql.ResolveParams) (interface{}, error) { return p.Source.(*geoip.Location).Longitude, nil }},
			"timezone":    &gql.Field{Type: gql.String, Resolve: func(p gql.ResolveParams) (interface{}, error) { return p.Source.(*geoip.Location).Timezone, nil }},
			"asn":         &gql.Field{Type: gql.Int, Resolve: func(p gql.ResolveParams) (interface{}, error) { return int(p.Source.(*geoip.Location).ASN), nil }},
			"asnOrg":      &gql.Field{Type: gql.String, Resolve: func(p gql.ResolveParams) (interface{}, error) { return p.Source.(*geoip.Location).ASNOrg, nil }},
		},
	})
	homepageItemType := gql.NewObject(gql.ObjectConfig{
		Name:        "HomepageItem",
		Description: i18n.T(lang, "web.docs.graphql.schema.type", map[string]any{"name": "HomepageItem"}),
		Fields: gql.Fields{
			"id":          &gql.Field{Type: gql.String},
			"label":       &gql.Field{Type: gql.String},
			"url":         &gql.Field{Type: gql.String},
			"description": &gql.Field{Type: gql.String},
		},
	})
	homepageActionType := gql.NewObject(gql.ObjectConfig{
		Name:        "HomepageAction",
		Description: i18n.T(lang, "web.docs.graphql.schema.type", map[string]any{"name": "HomepageAction"}),
		Fields: gql.Fields{
			"id":      &gql.Field{Type: gql.String},
			"label":   &gql.Field{Type: gql.String},
			"url":     &gql.Field{Type: gql.String},
			"primary": &gql.Field{Type: gql.Boolean},
		},
	})
	homepageBadgeType := gql.NewObject(gql.ObjectConfig{
		Name:        "HomepageBadge",
		Description: i18n.T(lang, "web.docs.graphql.schema.type", map[string]any{"name": "HomepageBadge"}),
		Fields: gql.Fields{
			"label":  &gql.Field{Type: gql.String},
			"status": &gql.Field{Type: gql.String},
		},
	})
	homepageCommandType := gql.NewObject(gql.ObjectConfig{
		Name:        "HomepageCommand",
		Description: i18n.T(lang, "web.docs.graphql.schema.type", map[string]any{"name": "HomepageCommand"}),
		Fields: gql.Fields{
			"id":      &gql.Field{Type: gql.String},
			"lang":    &gql.Field{Type: gql.String},
			"command": &gql.Field{Type: gql.String},
		},
	})
	homepageStatType := gql.NewObject(gql.ObjectConfig{
		Name:        "HomepageStat",
		Description: i18n.T(lang, "web.docs.graphql.schema.type", map[string]any{"name": "HomepageStat"}),
		Fields: gql.Fields{
			"id":    &gql.Field{Type: gql.String},
			"label": &gql.Field{Type: gql.String},
			"value": &gql.Field{Type: gql.String},
		},
	})
	homepageSectionType := gql.NewObject(gql.ObjectConfig{
		Name:        "HomepageSection",
		Description: i18n.T(lang, "web.docs.graphql.schema.type", map[string]any{"name": "HomepageSection"}),
		Fields: gql.Fields{
			"id":          &gql.Field{Type: gql.String},
			"title":       &gql.Field{Type: gql.String},
			"description": &gql.Field{Type: gql.String},
			"items":       &gql.Field{Type: gql.NewList(homepageItemType)},
			"commands":    &gql.Field{Type: gql.NewList(homepageCommandType)},
			"component":   &gql.Field{Type: gql.String},
		},
	})
	homepageDataType := gql.NewObject(gql.ObjectConfig{
		Name:        "HomepageData",
		Description: i18n.T(lang, "web.docs.graphql.schema.type", map[string]any{"name": "HomepageData"}),
		Fields: gql.Fields{
			"title":         &gql.Field{Type: gql.String},
			"description":   &gql.Field{Type: gql.String},
			"badge":         &gql.Field{Type: homepageBadgeType},
			"leadComponent": &gql.Field{Type: gql.String, Resolve: healthMapField("lead_component")},
			"actions":       &gql.Field{Type: gql.NewList(homepageActionType)},
			"stats":         &gql.Field{Type: gql.NewList(homepageStatType)},
			"sections":      &gql.Field{Type: gql.NewList(homepageSectionType)},
		},
	})
	aboutDataType := gql.NewObject(gql.ObjectConfig{
		Name:        "AboutData",
		Description: i18n.T(lang, "web.docs.graphql.schema.type", map[string]any{"name": "AboutData"}),
		Fields: gql.Fields{
			"title":   &gql.Field{Type: gql.String},
			"content": &gql.Field{Type: gql.String},
			"format":  &gql.Field{Type: gql.String},
		},
	})
	dpoDataType := gql.NewObject(gql.ObjectConfig{
		Name:        "DPOData",
		Description: i18n.T(lang, "web.docs.graphql.schema.type", map[string]any{"name": "DPOData"}),
		Fields: gql.Fields{
			"name":  &gql.Field{Type: gql.String},
			"email": &gql.Field{Type: gql.String},
			"privacyUrl": &gql.Field{Type: gql.String, Resolve: func(p gql.ResolveParams) (interface{}, error) {
				data, ok := p.Source.(map[string]interface{})
				if !ok {
					return nil, nil
				}
				return data["privacy_url"], nil
			}},
		},
	})
	apiVersionType := healthObjectType(lang, "AutoDiscoverAPI", gql.Fields{
		"currentVersion": &gql.Field{Type: gql.String, Resolve: healthMapField("current_version")},
	})
	stringEntryType := healthObjectType(lang, "StringEntry", gql.Fields{
		"key":   &gql.Field{Type: gql.NewNonNull(gql.String)},
		"value": &gql.Field{Type: gql.String},
	})
	autoDiscoverType := healthObjectType(lang, "AutoDiscoverData", gql.Fields{
		"name":          &gql.Field{Type: gql.String},
		"version":       &gql.Field{Type: gql.String},
		"api":           &gql.Field{Type: apiVersionType},
		"urls":          &gql.Field{Type: gql.NewList(gql.String)},
		"cliVersions":   &gql.Field{Type: gql.NewList(stringEntryType), Resolve: func(p gql.ResolveParams) (interface{}, error) { return mapEntries(p.Source, "cli_versions"), nil }},
		"cliMinVersion": &gql.Field{Type: gql.String, Resolve: healthMapField("cli_min_version")},
		"onion":         &gql.Field{Type: gql.String},
		"i2p":           &gql.Field{Type: gql.String},
	})
	apiRootLinksType := healthObjectType(lang, "APIRootLinks", gql.Fields{
		"about": &gql.Field{Type: gql.String}, "health": &gql.Field{Type: gql.String},
		"openapi": &gql.Field{Type: gql.String}, "graphql": &gql.Field{Type: gql.String},
		"zipcodes": &gql.Field{Type: gql.String}, "geoip": &gql.Field{Type: gql.String}, "discovery": &gql.Field{Type: gql.String},
	})
	apiRootType := healthObjectType(lang, "APIRootData", gql.Fields{
		"name": &gql.Field{Type: gql.String}, "version": &gql.Field{Type: gql.String},
		"apiVersion": &gql.Field{Type: gql.String, Resolve: healthMapField("api_version")},
		"baseUrl":    &gql.Field{Type: gql.String, Resolve: healthMapField("base_url")},
		"links":      &gql.Field{Type: apiRootLinksType},
	})
	helpPageType := healthObjectType(lang, "HelpPage", gql.Fields{
		"title": &gql.Field{Type: gql.String}, "path": &gql.Field{Type: gql.String},
	})
	helpDataType := healthObjectType(lang, "HelpData", gql.Fields{
		"title": &gql.Field{Type: gql.String}, "content": &gql.Field{Type: gql.String}, "format": &gql.Field{Type: gql.String},
		"pages": &gql.Field{Type: gql.NewList(helpPageType)},
	})
	mcpToolType := healthObjectType(lang, "MCPHelpTool", gql.Fields{
		"name": &gql.Field{Type: gql.String}, "description": &gql.Field{Type: gql.String},
	})
	mcpAuthType := healthObjectType(lang, "MCPHelpAuth", gql.Fields{"scheme": &gql.Field{Type: gql.String}})
	mcpHelpType := healthObjectType(lang, "MCPHelpData", gql.Fields{
		"enabled": &gql.Field{Type: gql.Boolean}, "url": &gql.Field{Type: gql.String}, "aliases": &gql.Field{Type: gql.NewList(gql.String)},
		"auth": &gql.Field{Type: mcpAuthType}, "scopeNote": &gql.Field{Type: gql.String, Resolve: healthMapField("scope_note")},
		"tools": &gql.Field{Type: gql.NewList(mcpToolType)}, "project": &gql.Field{Type: gql.String},
	})
	privacySharingType := healthObjectType(lang, "PrivacySharing", gql.Fields{
		"condition": &gql.Field{Type: gql.String}, "when": &gql.Field{Type: gql.String}, "data": &gql.Field{Type: gql.String},
	})
	privacyServiceType := healthObjectType(lang, "PrivacyService", gql.Fields{
		"name": &gql.Field{Type: gql.String}, "purpose": &gql.Field{Type: gql.String},
		"dataSent":  &gql.Field{Type: gql.String, Resolve: healthMapField("data_sent")},
		"policyUrl": &gql.Field{Type: gql.String, Resolve: healthMapField("policy_url")},
	})
	privacySummaryType := healthObjectType(lang, "PrivacySummary", gql.Fields{
		"dataStoredOnServer": &gql.Field{Type: gql.Boolean, Resolve: healthMapField("data_stored_on_server")},
		"dataSold":           &gql.Field{Type: gql.Boolean, Resolve: healthMapField("data_sold")}, "userControl": &gql.Field{Type: gql.Boolean, Resolve: healthMapField("user_control")},
	})
	privacyCookieType := healthObjectType(lang, "PrivacyCookie", gql.Fields{
		"enabled": &gql.Field{Type: gql.Boolean}, "description": &gql.Field{Type: gql.String},
	})
	privacyCookiesType := healthObjectType(lang, "PrivacyCookies", gql.Fields{
		"essential": &gql.Field{Type: privacyCookieType}, "preferences": &gql.Field{Type: privacyCookieType}, "analytics": &gql.Field{Type: privacyCookieType},
	})
	privacyDataDetailsType := healthObjectType(lang, "PrivacyDataDetails", gql.Fields{
		"sold": &gql.Field{Type: gql.Boolean}, "storedOnServer": &gql.Field{Type: gql.Boolean, Resolve: healthMapField("stored_on_server")},
		"sharing": &gql.Field{Type: gql.NewList(privacySharingType)},
	})
	privacyTrackingType := healthObjectType(lang, "PrivacyTracking", gql.Fields{
		"enabled": &gql.Field{Type: gql.Boolean}, "type": &gql.Field{Type: gql.String}, "typeName": &gql.Field{Type: gql.String, Resolve: healthMapField("type_name")},
	})
	privacyRetentionType := healthObjectType(lang, "PrivacyRetention", gql.Fields{
		"period": &gql.Field{Type: gql.String}, "exportAvailable": &gql.Field{Type: gql.Boolean, Resolve: healthMapField("export_available")},
		"deletionAvailable": &gql.Field{Type: gql.Boolean, Resolve: healthMapField("deletion_available")},
	})
	privacyThirdPartyType := healthObjectType(lang, "PrivacyThirdParty", gql.Fields{
		"services": &gql.Field{Type: gql.NewList(privacyServiceType)},
	})
	privacyCCPAType := healthObjectType(lang, "PrivacyCCPA", gql.Fields{
		"applicable": &gql.Field{Type: gql.Boolean}, "optOutUrl": &gql.Field{Type: gql.String, Resolve: healthMapField("opt_out_url")},
		"userOptedOut": &gql.Field{Type: gql.Boolean, Resolve: healthMapField("user_opted_out")},
	})
	privacyContentType := healthObjectType(lang, "PrivacyContent", gql.Fields{
		"consentMessage": &gql.Field{Type: gql.String, Resolve: healthMapField("consent_message")},
		"dataUsage":      &gql.Field{Type: gql.String, Resolve: healthMapField("data_usage")},
	})
	privacyDataType := healthObjectType(lang, "PrivacyData", gql.Fields{
		"summary": &gql.Field{Type: privacySummaryType}, "cookies": &gql.Field{Type: privacyCookiesType},
		"data": &gql.Field{Type: privacyDataDetailsType}, "tracking": &gql.Field{Type: privacyTrackingType},
		"retention": &gql.Field{Type: privacyRetentionType}, "thirdParty": &gql.Field{Type: privacyThirdPartyType, Resolve: healthMapField("third_party")},
		"ccpa": &gql.Field{Type: privacyCCPAType}, "content": &gql.Field{Type: privacyContentType},
	})
	securityContactType := healthObjectType(lang, "SecurityContact", gql.Fields{
		"type": &gql.Field{Type: gql.String}, "value": &gql.Field{Type: gql.String},
	})
	securityPGPType := healthObjectType(lang, "SecurityPGP", gql.Fields{
		"available": &gql.Field{Type: gql.Boolean}, "url": &gql.Field{Type: gql.String}, "fingerprint": &gql.Field{Type: gql.String},
	})
	securityDataType := healthObjectType(lang, "SecurityData", gql.Fields{
		"contacts": &gql.Field{Type: gql.NewList(securityContactType)}, "expires": &gql.Field{Type: gql.String},
		"pgp": &gql.Field{Type: securityPGPType}, "policyUrl": &gql.Field{Type: gql.String, Resolve: healthMapField("policy_url")},
		"thanksUrl": &gql.Field{Type: gql.String, Resolve: healthMapField("thanks_url")}, "reportUrl": &gql.Field{Type: gql.String, Resolve: healthMapField("report_url")},
		"securityTxtUrl": &gql.Field{Type: gql.String, Resolve: healthMapField("security_txt_url")},
	})
	securityPolicyType := healthObjectType(lang, "SecurityPolicyData", gql.Fields{
		"policy": &gql.Field{Type: gql.String}, "scope": &gql.Field{Type: gql.String},
		"coordinatedDisclosure": &gql.Field{Type: gql.String, Resolve: healthMapField("coordinated_disclosure")},
		"safeHarbor":            &gql.Field{Type: gql.String, Resolve: healthMapField("safe_harbor")},
	})
	securityThanksEntryType := healthObjectType(lang, "SecurityThanksEntry", gql.Fields{
		"credit": &gql.Field{Type: gql.String}, "date": &gql.Field{Type: gql.String}, "severity": &gql.Field{Type: gql.String},
	})
	securityThanksType := healthObjectType(lang, "SecurityThanksData", gql.Fields{
		"entries": &gql.Field{Type: gql.NewList(securityThanksEntryType)},
	})
	termsDataType := healthObjectType(lang, "TermsData", gql.Fields{
		"title": &gql.Field{Type: gql.String}, "content": &gql.Field{Type: gql.String}, "format": &gql.Field{Type: gql.String},
	})
	healthCheckType := gql.NewObject(gql.ObjectConfig{
		Name:        "HealthCheck",
		Description: i18n.T(lang, "web.docs.graphql.schema.type", map[string]any{"name": "HealthCheck"}),
		Fields: gql.Fields{
			"name":    &gql.Field{Type: gql.NewNonNull(gql.String)},
			"status":  &gql.Field{Type: gql.NewNonNull(gql.String)},
			"message": &gql.Field{Type: gql.NewNonNull(gql.String)},
		},
	})
	healthStatType := gql.NewObject(gql.ObjectConfig{
		Name:        "HealthStat",
		Description: i18n.T(lang, "web.docs.graphql.schema.type", map[string]any{"name": "HealthStat"}),
		Fields: gql.Fields{
			"name":  &gql.Field{Type: gql.NewNonNull(gql.String)},
			"value": &gql.Field{Type: gql.Float},
		},
	})
	healthProjectType := healthObjectType(lang, "HealthProject", gql.Fields{
		"name": &gql.Field{Type: gql.String}, "tagline": &gql.Field{Type: gql.String}, "description": &gql.Field{Type: gql.String},
	})
	healthBuildType := healthObjectType(lang, "HealthBuild", gql.Fields{
		"commit": &gql.Field{Type: gql.String}, "date": &gql.Field{Type: gql.String},
	})
	healthSelfHealingType := healthObjectType(lang, "HealthSelfHealing", gql.Fields{
		"enabled": &gql.Field{Type: gql.Boolean}, "exhausted": &gql.Field{Type: gql.Boolean}, "attempts": &gql.Field{Type: gql.Int},
		"lastAttempt": &gql.Field{Type: gql.String, Resolve: healthMapField("last_attempt")},
		"nextAttempt": &gql.Field{Type: gql.String, Resolve: healthMapField("next_attempt")},
	})
	healthMaintenanceType := healthObjectType(lang, "HealthMaintenance", gql.Fields{
		"reason": &gql.Field{Type: gql.String}, "message": &gql.Field{Type: gql.String}, "since": &gql.Field{Type: gql.String},
		"selfHealing": &gql.Field{Type: healthSelfHealingType, Resolve: healthMapField("self_healing")},
	})
	healthTorType := healthObjectType(lang, "HealthTor", gql.Fields{
		"enabled": &gql.Field{Type: gql.Boolean}, "running": &gql.Field{Type: gql.Boolean}, "state": &gql.Field{Type: gql.String},
		"status": &gql.Field{Type: gql.String}, "hostname": &gql.Field{Type: gql.String},
	})
	healthI2PType := healthObjectType(lang, "HealthI2P", gql.Fields{
		"enabled": &gql.Field{Type: gql.Boolean}, "running": &gql.Field{Type: gql.Boolean}, "state": &gql.Field{Type: gql.String},
		"status": &gql.Field{Type: gql.String}, "hostname": &gql.Field{Type: gql.String}, "provider": &gql.Field{Type: gql.String},
	})
	healthCacheType := healthObjectType(lang, "HealthCache", gql.Fields{
		"fallback": &gql.Field{Type: gql.Boolean},
	})
	healthFeaturesType := healthObjectType(lang, "HealthFeatures", gql.Fields{
		"tor": &gql.Field{Type: healthTorType}, "i2p": &gql.Field{Type: healthI2PType}, "geoip": &gql.Field{Type: gql.String},
		"cache": &gql.Field{Type: healthCacheType}, "zipcodes": &gql.Field{Type: gql.Boolean},
	})
	healthDataType := gql.NewObject(gql.ObjectConfig{
		Name:        "HealthData",
		Description: i18n.T(lang, "web.docs.graphql.schema.type", map[string]any{"name": "HealthData"}),
		Fields: gql.Fields{
			"project":        &gql.Field{Type: healthProjectType},
			"status":         &gql.Field{Type: gql.String},
			"pendingRestart": &gql.Field{Type: gql.Boolean, Resolve: healthMapField("pending_restart")},
			"restartReason":  &gql.Field{Type: gql.NewList(gql.String), Resolve: healthMapField("restart_reason")},
			"maintenance":    &gql.Field{Type: healthMaintenanceType},
			"version":        &gql.Field{Type: gql.String},
			"goVersion":      &gql.Field{Type: gql.String, Resolve: healthMapField("go_version")},
			"build":          &gql.Field{Type: healthBuildType},
			"uptime":         &gql.Field{Type: gql.String},
			"mode":           &gql.Field{Type: gql.String},
			"dbType":         &gql.Field{Type: gql.String, Resolve: healthMapField("db_type")},
			"dbLocality":     &gql.Field{Type: gql.String, Resolve: healthMapField("db_locality")},
			"timestamp":      &gql.Field{Type: gql.String},
			"features":       &gql.Field{Type: healthFeaturesType},
			"checks": &gql.Field{Type: gql.NewList(healthCheckType), Resolve: func(p gql.ResolveParams) (interface{}, error) {
				return healthEntries(p.Source, "checks", "status")
			}},
			"stats": &gql.Field{Type: gql.NewList(healthStatType), Resolve: func(p gql.ResolveParams) (interface{}, error) {
				return healthEntries(p.Source, "stats", "value")
			}},
		},
	})
	root := gql.NewObject(gql.ObjectConfig{
		Name:        "Query",
		Description: i18n.T(lang, "web.docs.graphql.schema.type", map[string]any{"name": "Query"}),
		Fields: gql.Fields{
			"search": &gql.Field{
				Type: searchPageDataType,
				Args: gql.FieldConfigArgument{
					"q":      &gql.ArgumentConfig{Type: gql.String},
					"zip":    &gql.ArgumentConfig{Type: gql.String},
					"radius": &gql.ArgumentConfig{Type: gql.Float},
					"lat":    &gql.ArgumentConfig{Type: gql.Float},
					"lng":    &gql.ArgumentConfig{Type: gql.Float},
				},
				Resolve: func(p gql.ResolveParams) (interface{}, error) {
					reader, ok := store.(PublicSearchStore)
					if !ok {
						return nil, graphQLError(lang, "web.docs.graphql.schema.public_read_unavailable")
					}
					value, err := reader.ReadSearch(p.Args)
					if err != nil {
						return nil, err
					}
					return value, nil
				},
			},
			"apiRoot":              publicReadField(apiRootType, store, "apiRoot", lang),
			"apiAutodiscover":      publicReadField(autoDiscoverType, store, "apiAutodiscover", lang),
			"health":               publicReadField(healthDataType, store, "health", lang),
			"homepage":             publicReadField(homepageDataType, store, "homepage", lang),
			"serverAbout":          publicReadField(aboutDataType, store, "serverAbout", lang),
			"serverDpo":            publicReadField(dpoDataType, store, "serverDpo", lang),
			"serverHelp":           publicReadField(helpDataType, store, "serverHelp", lang),
			"serverHelpMcp":        publicReadField(mcpHelpType, store, "serverHelpMcp", lang),
			"serverPrivacy":        publicReadField(privacyDataType, store, "serverPrivacy", lang),
			"serverSecurity":       publicReadField(securityDataType, store, "serverSecurity", lang),
			"serverSecurityPolicy": publicReadField(securityPolicyType, store, "serverSecurityPolicy", lang),
			"serverSecurityThanks": publicReadField(securityThanksType, store, "serverSecurityThanks", lang),
			"serverTerms":          publicReadField(termsDataType, store, "serverTerms", lang),
			"zipcodesCode": &gql.Field{
				Type: zipType,
				Args: gql.FieldConfigArgument{"code": &gql.ArgumentConfig{Type: gql.NewNonNull(gql.String)}},
				Resolve: func(p gql.ResolveParams) (interface{}, error) {
					code, ok := p.Args["code"].(string)
					if !ok || len(code) != 5 || !isDigits(code) {
						return nil, graphQLError(lang, "client.api.errors.invalid_zipcode")
					}
					value, err := strconv.Atoi(code)
					if err != nil {
						return nil, graphQLError(lang, "client.api.errors.invalid_zipcode")
					}
					result, err := store.SearchByZipCode(value)
					if err != nil {
						return nil, graphQLError(lang, "client.api.errors.internal_error")
					}
					if result == nil {
						return nil, nil
					}
					return *result, nil
				},
			},
			"zipcodesSearch": &gql.Field{
				Type: gql.NewList(zipType),
				Args: gql.FieldConfigArgument{
					"q":     &gql.ArgumentConfig{Type: gql.NewNonNull(gql.String)},
					"page":  &gql.ArgumentConfig{Type: gql.Int, DefaultValue: 1},
					"limit": &gql.ArgumentConfig{Type: gql.Int, DefaultValue: 250},
				},
				Resolve: func(p gql.ResolveParams) (interface{}, error) {
					query, _ := p.Args["q"].(string)
					query = strings.TrimSpace(query)
					var results []database.Zipcode
					var err error
					switch {
					case len(query) == 5 && isDigits(query):
						var code int
						code, err = strconv.Atoi(query)
						if err == nil {
							var result *database.Zipcode
							result, err = store.SearchByZipCode(code)
							if result != nil {
								results = []database.Zipcode{*result}
							}
						}
					case len(query) == 2 && !isDigits(query) && isLetters(query):
						results, err = store.SearchByState(query)
					case strings.Contains(query, ","):
						parts := strings.SplitN(query, ",", 2)
						results, err = store.SearchByStateAndCity(strings.TrimSpace(parts[1]), strings.TrimSpace(parts[0]))
					case isDigits(query):
						results, err = store.SearchByPrefix(query)
					default:
						results, err = store.SearchByCity(query)
					}
					if err != nil {
						return nil, graphQLError(lang, "client.api.errors.internal_error")
					}
					return paginateZipcodes(results, p.Args)
				},
			},
			"zipcodesCityCity": &gql.Field{
				Type: gql.NewList(zipType),
				Args: gql.FieldConfigArgument{
					"city":  &gql.ArgumentConfig{Type: gql.NewNonNull(gql.String)},
					"page":  &gql.ArgumentConfig{Type: gql.Int, DefaultValue: 1},
					"limit": &gql.ArgumentConfig{Type: gql.Int, DefaultValue: 250},
				},
				Resolve: func(p gql.ResolveParams) (interface{}, error) {
					city, _ := p.Args["city"].(string)
					results, err := store.SearchByCity(city)
					if err != nil {
						return nil, graphQLError(lang, "client.api.errors.internal_error")
					}
					return paginateZipcodes(results, p.Args)
				},
			},
			"zipcodesStateState": &gql.Field{
				Type: gql.NewList(zipType),
				Args: gql.FieldConfigArgument{
					"state": &gql.ArgumentConfig{Type: gql.NewNonNull(gql.String)},
					"page":  &gql.ArgumentConfig{Type: gql.Int, DefaultValue: 1},
					"limit": &gql.ArgumentConfig{Type: gql.Int, DefaultValue: 250},
				},
				Resolve: func(p gql.ResolveParams) (interface{}, error) {
					state, _ := p.Args["state"].(string)
					results, err := store.SearchByState(state)
					if err != nil {
						return nil, graphQLError(lang, "client.api.errors.internal_error")
					}
					return paginateZipcodes(results, p.Args)
				},
			},
			"zipcodesAutocomplete": &gql.Field{
				Type: autocompleteType,
				Args: gql.FieldConfigArgument{"q": &gql.ArgumentConfig{Type: gql.NewNonNull(gql.String)}, "limit": &gql.ArgumentConfig{Type: gql.Int, DefaultValue: 10}},
				Resolve: func(p gql.ResolveParams) (interface{}, error) {
					query, _ := p.Args["q"].(string)
					limit, _ := p.Args["limit"].(int)
					if limit < 1 || limit > 50 {
						return nil, graphQLError(lang, "client.api.errors.invalid_limit")
					}
					suggestions, err := store.AutoComplete(query, limit)
					if err != nil {
						return nil, graphQLError(lang, "client.api.errors.internal_error")
					}
					return map[string]interface{}{"suggestions": suggestions}, nil
				},
			},
			"zipcodesNearby": &gql.Field{
				Type: gql.NewList(nearbyType),
				Args: gql.FieldConfigArgument{
					"zip": &gql.ArgumentConfig{Type: gql.String}, "lat": &gql.ArgumentConfig{Type: gql.Float}, "lng": &gql.ArgumentConfig{Type: gql.Float}, "radius": &gql.ArgumentConfig{Type: gql.NewNonNull(gql.Float)},
					"page": &gql.ArgumentConfig{Type: gql.Int, DefaultValue: 1}, "limit": &gql.ArgumentConfig{Type: gql.Int, DefaultValue: 250},
				},
				Resolve: func(p gql.ResolveParams) (interface{}, error) {
					radius, _ := p.Args["radius"].(float64)
					var latitude, longitude float64
					if code, _ := p.Args["zip"].(string); code != "" {
						if len(code) != 5 || !isDigits(code) {
							return nil, graphQLError(lang, "client.api.errors.invalid_zipcode")
						}
						value, _ := strconv.Atoi(code)
						origin, err := store.SearchByZipCode(value)
						if err != nil || origin == nil {
							return nil, graphQLError(lang, "client.api.errors.not_found")
						}
						latitude, err = strconv.ParseFloat(origin.GetLatitudeString(), 64)
						if err == nil {
							longitude, err = strconv.ParseFloat(origin.GetLongitudeString(), 64)
						}
						if err != nil {
							return nil, graphQLError(lang, "client.api.errors.missing_coordinates")
						}
					} else {
						var latitudeOK, longitudeOK bool
						latitude, latitudeOK = p.Args["lat"].(float64)
						longitude, longitudeOK = p.Args["lng"].(float64)
						if !latitudeOK || !longitudeOK {
							return nil, graphQLError(lang, "client.api.errors.missing_parameter")
						}
					}
					results, err := store.SearchWithinRadius(latitude, longitude, radius)
					if err != nil {
						return nil, graphQLError(lang, "client.api.errors.invalid_search")
					}
					return paginateNearby(results, p.Args), nil
				},
			},
			"zipcodesRandom": &gql.Field{Type: zipType, Resolve: func(p gql.ResolveParams) (interface{}, error) {
				result, err := store.GetRandom()
				if err != nil {
					return nil, graphQLError(lang, "client.api.errors.internal_error")
				}
				return result, nil
			}},
			"zipcodes": &gql.Field{Type: gql.NewList(zipType), Resolve: func(p gql.ResolveParams) (interface{}, error) {
				datasetStore, ok := store.(DatasetStore)
				if !ok {
					return nil, graphQLError(lang, "errors.service_unavailable")
				}
				return datasetStore.GetDataset()
			}},
			"me": &gql.Field{Type: locationType, Resolve: func(p gql.ResolveParams) (interface{}, error) {
				ip, _ := p.Context.Value(callerIPContextKey{}).(string)
				return geoip.LookupOrIP(ip)
			}},
			"geoip": &gql.Field{Type: locationType, Args: gql.FieldConfigArgument{"ip": &gql.ArgumentConfig{Type: gql.NewNonNull(gql.String)}}, Resolve: func(p gql.ResolveParams) (interface{}, error) {
				ip, _ := p.Args["ip"].(string)
				return geoip.LookupOrIP(ip)
			}},
			"zipcodesStats": &gql.Field{Type: statsType, Resolve: func(p gql.ResolveParams) (interface{}, error) {
				stats, err := store.GetStats()
				if err != nil {
					return nil, graphQLError(lang, "client.api.errors.internal_error")
				}
				return stats, nil
			}},
		},
	})
	for _, object := range []*gql.Object{
		zipType, nearbyType, statsType, autocompleteType, homepageItemType, homepageActionType, homepageSectionType, homepageDataType, aboutDataType,
		apiRootLinksType, apiRootType,
		dpoDataType, apiVersionType, stringEntryType, autoDiscoverType, helpPageType, helpDataType, mcpToolType, mcpAuthType, mcpHelpType,
		privacySharingType, privacyServiceType, privacySummaryType, privacyCookieType, privacyCookiesType, privacyDataDetailsType,
		privacyTrackingType, privacyRetentionType, privacyThirdPartyType, privacyCCPAType, privacyContentType, privacyDataType,
		securityContactType, securityPGPType, securityDataType, securityPolicyType, securityThanksEntryType, securityThanksType, termsDataType,
		locationType, root,
	} {
		for name, field := range object.Fields() {
			field.Description = i18n.T(lang, "web.docs.graphql.schema.field", map[string]any{"name": name})
		}
	}
	return gql.NewSchema(gql.SchemaConfig{Query: root})
}

// SchemaSDL returns the deterministic, English-language schema snapshot.
func SchemaSDL() (string, error) {
	schema, err := NewSchema(nil, "en")
	if err != nil {
		return "", err
	}
	typeMap := schema.TypeMap()
	names := make([]string, 0, len(typeMap))
	for name := range typeMap {
		if !strings.HasPrefix(name, "__") && !isBuiltinScalar(name) {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	var output strings.Builder
	for _, name := range names {
		if err := appendSchemaType(&output, typeMap[name]); err != nil {
			return "", err
		}
	}
	return strings.TrimRight(output.String(), "\n") + "\n", nil
}

func appendSchemaType(output *strings.Builder, value gql.Type) error {
	writeDescription := func(description string) {
		if description != "" {
			output.WriteString(strconv.Quote(description))
			output.WriteByte('\n')
		}
	}
	switch definition := value.(type) {
	case *gql.Scalar:
		writeDescription(definition.Description())
		fmt.Fprintf(output, "scalar %s\n\n", definition.Name())
	case *gql.Object:
		writeDescription(definition.Description())
		fmt.Fprintf(output, "type %s", definition.Name())
		interfaces := definition.Interfaces()
		if len(interfaces) > 0 {
			interfaceNames := make([]string, 0, len(interfaces))
			for _, interfaceType := range interfaces {
				interfaceNames = append(interfaceNames, interfaceType.Name())
			}
			sort.Strings(interfaceNames)
			fmt.Fprintf(output, " implements %s", strings.Join(interfaceNames, " & "))
		}
		output.WriteString(" {\n")
		fields := definition.Fields()
		for _, name := range sortedFieldNames(fields) {
			field := fields[name]
			writeDescriptionIndented(output, field.Description)
			fmt.Fprintf(output, "  %s", name)
			if len(field.Args) > 0 {
				arguments := append([]*gql.Argument(nil), field.Args...)
				sort.Slice(arguments, func(i, j int) bool { return arguments[i].Name() < arguments[j].Name() })
				output.WriteByte('(')
				for index, argument := range arguments {
					if index > 0 {
						output.WriteString(", ")
					}
					fmt.Fprintf(output, "%s: %s", argument.Name(), argument.Type.String())
				}
				output.WriteByte(')')
			}
			fmt.Fprintf(output, ": %s\n", field.Type.String())
		}
		output.WriteString("}\n\n")
	case *gql.Enum:
		writeDescription(definition.Description())
		fmt.Fprintf(output, "enum %s {\n", definition.Name())
		for _, enumValue := range definition.Values() {
			writeDescriptionIndented(output, enumValue.Description)
			fmt.Fprintf(output, "  %s\n", enumValue.Name)
		}
		output.WriteString("}\n\n")
	case *gql.InputObject:
		writeDescription(definition.Description())
		fmt.Fprintf(output, "input %s {\n", definition.Name())
		fields := definition.Fields()
		fieldNames := make([]string, 0, len(fields))
		for name := range fields {
			fieldNames = append(fieldNames, name)
		}
		sort.Strings(fieldNames)
		for _, name := range fieldNames {
			field := fields[name]
			writeDescriptionIndented(output, field.Description())
			fmt.Fprintf(output, "  %s: %s\n", name, field.Type.String())
		}
		output.WriteString("}\n\n")
	case *gql.Interface:
		writeDescription(definition.Description())
		fmt.Fprintf(output, "interface %s {\n", definition.Name())
		fields := definition.Fields()
		for _, name := range sortedFieldNames(fields) {
			fmt.Fprintf(output, "  %s: %s\n", name, fields[name].Type.String())
		}
		output.WriteString("}\n\n")
	case *gql.Union:
		writeDescription(definition.Description())
		members := definition.Types()
		memberNames := make([]string, 0, len(members))
		for _, member := range members {
			memberNames = append(memberNames, member.Name())
		}
		sort.Strings(memberNames)
		fmt.Fprintf(output, "union %s = %s\n\n", definition.Name(), strings.Join(memberNames, " | "))
	}
	return nil
}

func sortedFieldNames(fields gql.FieldDefinitionMap) []string {
	names := make([]string, 0, len(fields))
	for name := range fields {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func writeDescriptionIndented(output *strings.Builder, description string) {
	if description != "" {
		fmt.Fprintf(output, "  %s\n", strconv.Quote(description))
	}
}

func isBuiltinScalar(name string) bool {
	switch name {
	case "String", "Int", "Float", "Boolean", "ID":
		return true
	default:
		return false
	}
}

func healthMapField(key string) gql.FieldResolveFn {
	return func(p gql.ResolveParams) (interface{}, error) {
		data, ok := p.Source.(map[string]interface{})
		if !ok {
			return nil, nil
		}
		return data[key], nil
	}
}

func healthObjectType(language, name string, fields gql.Fields) *gql.Object {
	for fieldName, field := range fields {
		if field.Resolve == nil {
			field.Resolve = healthMapField(fieldName)
		}
	}
	return gql.NewObject(gql.ObjectConfig{
		Name:        name,
		Description: i18n.T(language, "web.docs.graphql.schema.type", map[string]any{"name": name}),
		Fields:      fields,
	})
}

func healthEntries(source interface{}, group, valueKey string) ([]map[string]interface{}, error) {
	data, ok := source.(map[string]interface{})
	if !ok {
		return nil, nil
	}
	values, ok := data[group].(map[string]interface{})
	if !ok {
		return []map[string]interface{}{}, nil
	}
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	entries := make([]map[string]interface{}, 0, len(keys))
	for _, key := range keys {
		value := values[key]
		entry := map[string]interface{}{"name": key, valueKey: value}
		if group == "checks" {
			entry["message"] = ""
		}
		entries = append(entries, entry)
	}
	return entries, nil
}

func mapEntries(source interface{}, key string) []map[string]interface{} {
	data, ok := source.(map[string]interface{})
	if !ok {
		return []map[string]interface{}{}
	}
	values, ok := data[key].(map[string]interface{})
	if !ok {
		return []map[string]interface{}{}
	}
	keys := make([]string, 0, len(values))
	for name := range values {
		keys = append(keys, name)
	}
	sort.Strings(keys)
	entries := make([]map[string]interface{}, 0, len(keys))
	for _, name := range keys {
		entries = append(entries, map[string]interface{}{"key": name, "value": values[name]})
	}
	return entries
}

func publicReadField(output gql.Output, store ZIPStore, name, language string) *gql.Field {
	return &gql.Field{
		Type: output,
		Resolve: func(p gql.ResolveParams) (interface{}, error) {
			reader, ok := store.(PublicReadStore)
			if !ok {
				return nil, fmt.Errorf("%s", i18n.T(language, "web.docs.graphql.schema.public_read_unavailable", nil))
			}
			return reader.ReadPublic(name)
		},
	}
}

func paginateZipcodes(records []database.Zipcode, args map[string]interface{}) ([]database.Zipcode, error) {
	page, _ := args["page"].(int)
	limit, _ := args["limit"].(int)
	if page == 0 {
		page = 1
	}
	if limit == 0 {
		limit = 250
	}
	if page < 1 || limit < 1 || limit > 250 {
		return nil, fmt.Errorf("invalid pagination")
	}
	start := (page - 1) * limit
	if start >= len(records) {
		return []database.Zipcode{}, nil
	}
	end := start + limit
	if end > len(records) {
		end = len(records)
	}
	return records[start:end], nil
}

func paginateNearby(records []database.NearbyZipcode, args map[string]interface{}) []database.NearbyZipcode {
	page, _ := args["page"].(int)
	limit, _ := args["limit"].(int)
	if page < 1 {
		page = 1
	}
	if limit < 1 || limit > 250 {
		limit = 250
	}
	start := (page - 1) * limit
	if start >= len(records) {
		return []database.NearbyZipcode{}
	}
	end := start + limit
	if end > len(records) {
		end = len(records)
	}
	return records[start:end]
}

func graphQLError(language, key string) error {
	code, status := "SERVER_ERROR", 500
	switch key {
	case "client.api.errors.invalid_zipcode":
		code, status = "INVALID_FORMAT", 400
	case "client.api.errors.invalid_limit":
		code, status = "INVALID_LIMIT", 400
	case "client.api.errors.invalid_search":
		code, status = "INVALID_SEARCH", 400
	case "client.api.errors.missing_coordinates":
		code, status = "MISSING_COORDINATES", 400
	case "client.api.errors.missing_parameter":
		code, status = "MISSING_PARAMETER", 400
	case "client.api.errors.not_found":
		code, status = "NOT_FOUND", 404
	case "errors.service_unavailable":
		code, status = "SERVICE_UNAVAILABLE", 503
	case "errors.validation_failed":
		code, status = "VALIDATION_ERROR", 400
	}
	return NewResolverError(i18n.T(language, key, nil), code, status)
}

// NewResolverError carries the canonical REST error code and HTTP status into
// GraphQL error extensions without exposing internal handler details.
func NewResolverError(message, code string, status int) error {
	return resolverError{message: message, code: code, status: status}
}

type resolverError struct {
	message string
	code    string
	status  int
}

func (failure resolverError) Error() string { return failure.message }

func (failure resolverError) Extensions() map[string]interface{} {
	return map[string]interface{}{"code": failure.code, "status": failure.status}
}

func isLetters(value string) bool {
	if value == "" {
		return false
	}
	for _, character := range value {
		if (character < 'A' || character > 'Z') && (character < 'a' || character > 'z') {
			return false
		}
	}
	return true
}
