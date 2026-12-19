package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"math/big"
	"testing"
	"time"
)

func TestHostInventoryDistinctTLSKeys(t *testing.T) {
	now := time.Now()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	other, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	leaf := func(k *ecdsa.PrivateKey, serial int64) tls.Certificate {
		t.Helper()
		c := &x509.Certificate{SerialNumber: big.NewInt(serial), NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Minute)}
		der, err := x509.CreateCertificate(rand.Reader, c, c, &k.PublicKey, k)
		if err != nil {
			t.Fatal(err)
		}
		return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: k}
	}
	browser := leaf(key, 1)
	for _, tc := range []struct {
		name   string
		client tls.Certificate
		want   bool
	}{
		{"distinct", leaf(other, 2), true}, {"same-key-new-cert", leaf(key, 3), false}, {"missing", tls.Certificate{}, false}, {"malformed", tls.Certificate{Certificate: [][]byte{{1}}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := hostInventoryDistinctTLSKeys(browser, tc.client); got != tc.want {
				t.Fatalf("distinct=%v want %v", got, tc.want)
			}
		})
	}
}
