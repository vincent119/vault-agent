package infra

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

func TestNewK8sRepository_InvalidKubeconfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "kubeconfig")
	if err := os.WriteFile(path, []byte("invalid: ["), 0o600); err != nil {
		t.Fatalf("write kubeconfig: %v", err)
	}

	repository, err := NewK8sRepository(path)
	if err == nil {
		t.Fatal("NewK8sRepository() error = nil, want error")
	}
	if repository != nil {
		t.Fatal("NewK8sRepository() repository must be nil after config failure")
	}
}

func TestK8sRepository_GetSecret(t *testing.T) {
	client := fake.NewSimpleClientset(&corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "database"},
		Data:       map[string][]byte{"username": []byte("app")},
	})
	repository := &K8sRepository{client: client}

	secret, err := repository.GetSecret(context.Background(), "team-a", "database")
	if err != nil {
		t.Fatalf("GetSecret() error = %v", err)
	}
	if secret.Name != "database" || string(secret.Data["username"]) != "app" {
		t.Fatalf("GetSecret() = %+v, want stored secret", secret)
	}

	wantErr := errors.New("get failed")
	client.PrependReactor("get", "secrets", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, wantErr
	})
	if _, err := repository.GetSecret(context.Background(), "team-a", "database"); !errors.Is(err, wantErr) {
		t.Fatalf("GetSecret() error = %v, want %v", err, wantErr)
	}
}

func TestK8sRepository_UpdateSecret(t *testing.T) {
	client := fake.NewSimpleClientset(&corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "database"},
	})
	repository := &K8sRepository{client: client}
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "database"},
		Data:       map[string][]byte{"password": []byte("rotated")},
	}

	if err := repository.UpdateSecret(context.Background(), secret); err != nil {
		t.Fatalf("UpdateSecret() error = %v", err)
	}
	stored, err := client.CoreV1().Secrets("team-a").Get(context.Background(), "database", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("read updated secret: %v", err)
	}
	if string(stored.Data["password"]) != "rotated" {
		t.Fatalf("updated password = %q, want rotated", stored.Data["password"])
	}

	wantErr := errors.New("update failed")
	client.PrependReactor("update", "secrets", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, wantErr
	})
	if err := repository.UpdateSecret(context.Background(), secret); !errors.Is(err, wantErr) {
		t.Fatalf("UpdateSecret() error = %v, want %v", err, wantErr)
	}
}

func TestK8sRepository_ListSecretsByLabel(t *testing.T) {
	client := fake.NewSimpleClientset(
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "managed", Labels: map[string]string{"managed": "true"}}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "ignored", Labels: map[string]string{"managed": "false"}}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "team-b", Name: "other", Labels: map[string]string{"managed": "true"}}},
	)
	repository := &K8sRepository{client: client}

	secrets, err := repository.ListSecretsByLabel(context.Background(), "team-a", "managed=true")
	if err != nil {
		t.Fatalf("ListSecretsByLabel() error = %v", err)
	}
	if len(secrets) != 1 || secrets[0].Name != "managed" {
		t.Fatalf("ListSecretsByLabel() = %+v, want team-a/managed", secrets)
	}

	wantErr := errors.New("list failed")
	client.PrependReactor("list", "secrets", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, wantErr
	})
	if _, err := repository.ListSecretsByLabel(context.Background(), "team-a", "managed=true"); !errors.Is(err, wantErr) {
		t.Fatalf("ListSecretsByLabel() error = %v, want %v", err, wantErr)
	}
}
