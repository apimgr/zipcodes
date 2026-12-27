package app

import (
	"testing"

	"github.com/apimgr/zipcodes/src/config"
)

func TestSecretConfigComparisonsDetectCredentialChanges(t *testing.T) {
	leftMetrics := config.SecretRootLokiMetrics{
		Token:    config.SecretRootLokiTokens{Push: "push-token", Pull: "pull-token"},
		Username: "loki-user",
		Password: "loki-password",
	}
	rightMetrics := leftMetrics
	if !sameSecretLokiMetrics(leftMetrics, rightMetrics) {
		t.Fatal("matching Loki metric credentials were reported changed")
	}
	rightMetrics.Password = "changed-password"
	if sameSecretLokiMetrics(leftMetrics, rightMetrics) {
		t.Fatal("changed Loki metric password was not detected")
	}

	leftLogging := config.SecretLoggingConfig{Remote: config.SecretRemoteLoggingConfig{
		Loki: config.SecretLokiLoggingConfig{Auth: config.SecretLokiLoggingAuthConfig{
			BearerToken: "bearer-token",
			Username:    "loki-user",
			Password:    "loki-password",
		}},
	}}
	rightLogging := leftLogging
	if !sameSecretLokiLogging(leftLogging, rightLogging) {
		t.Fatal("matching Loki logging credentials were reported changed")
	}
	rightLogging.Remote.Loki.Auth.BearerToken = "changed-token"
	if sameSecretLokiLogging(leftLogging, rightLogging) {
		t.Fatal("changed Loki bearer token was not detected")
	}
	if !secretStringEqual("", "") || secretStringEqual("first", "second") {
		t.Fatal("constant-time secret string comparison returned an incorrect equality result")
	}
}
