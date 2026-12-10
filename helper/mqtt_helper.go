package helper

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"log"
	"net/url"
	"os"

	"github.com/eclipse/paho.golang/autopaho"
	"github.com/eclipse/paho.golang/paho"
)

const (
	// Topic is where meter readings are published.
	Topic = "intelligent-home/sensor-data/v1"

	username     = "rtlamr"
	publishQueue = 64
)

func NewTLSConfig() *tls.Config {
	// Trusted CA(s) used to verify the broker certificate.
	certpool := x509.NewCertPool()
	pemCerts, err := os.ReadFile("certs/ca.crt")
	if err != nil {
		log.Fatal(err)
	}
	certpool.AppendCertsFromPEM(pemCerts)

	// Client certificate/key pair presented to the broker.
	cert, err := tls.LoadX509KeyPair("certs/client.crt", "certs/client.key")
	if err != nil {
		log.Fatal(err)
	}

	return &tls.Config{
		MinVersion:   tls.VersionTLS12,
		RootCAs:      certpool,
		Certificates: []tls.Certificate{cert},
	}
}

// Connect connects to the MQTT broker and waits until the connection is up.
// The broker url is read from the MQTT_BROKER_URL environment variable.
func Connect(ctx context.Context) *autopaho.ConnectionManager {

	brokerUrl := os.Getenv("MQTT_BROKER_URL")
	var password = readFile("rtlamr_mqtt_password")

	u, err := url.Parse(brokerUrl)
	if err != nil {
		panic(err)
	}

	cliCfg := autopaho.ClientConfig{
		ServerUrls:      []*url.URL{u},
		TlsCfg:          NewTLSConfig(),
		ConnectUsername: username,
		ConnectPassword: []byte(password),
		KeepAlive:       300, // seconds
		// CleanStartOnInitialConnection defaults to false. Setting this to true will clear the session on the first connection.
		CleanStartOnInitialConnection: false,
		// SessionExpiryInterval - Seconds that a session will survive after disconnection.
		// It is important to set this because otherwise, any queued messages will be lost if the connection drops and
		// the server will not queue messages while it is down.
		SessionExpiryInterval: 60,
		Errors:                log.New(os.Stdout, "", 0),
		PahoErrors:            log.New(os.Stdout, "", 0),
		OnConnectionUp: func(cm *autopaho.ConnectionManager, connAck *paho.Connack) {
			log.Printf("MQTT|Connected|user|%s|url|%s", username, brokerUrl)
		},
		OnConnectError: func(err error) {
			log.Printf("MQTT|connect|error|user|%s|url|%s|%s", username, brokerUrl, err)
		},
		ClientConfig: paho.ClientConfig{
			// QoS 1 needs a client id that is unique (the broker uses the username as client id).
			ClientID: username,
			OnPublishReceived: []func(paho.PublishReceived) (bool, error){
				func(pr paho.PublishReceived) (bool, error) {
					log.Printf("MQTT|received|topic|%s|body|%s|retain|%t", pr.Packet.Topic, pr.Packet.Payload, pr.Packet.Retain)
					return true, nil
				}},
			OnClientError: func(err error) { log.Printf("MQTT|client|error|%s", err) },
			OnServerDisconnect: func(d *paho.Disconnect) {
				if d.Properties != nil {
					log.Printf("MQTT|disconnected|user|%s|url|%s|%s", username, brokerUrl, d.Properties.ReasonString)
				} else {
					log.Printf("MQTT|disconnected|user|%s|url|%s|%d", username, brokerUrl, d.ReasonCode)
				}
			},
		},
	}

	log.Printf("MQTT|Connect|user|%s|url|%s", username, brokerUrl)
	c, err := autopaho.NewConnection(ctx, cliCfg)
	if err != nil {
		log.Printf("MQTT|Connect|user|%s|url|%s|error", username, brokerUrl)
		log.Fatal(err)
	}

	// Wait for the connection to come up
	if err = c.AwaitConnection(ctx); err != nil {
		log.Printf("MQTT|Connect|user|%s|url|%s|connection|error", username, brokerUrl)
		log.Fatal(err)
	}

	return c
}

// StartPublisher publishes every payload sent on the returned channel (QoS 1)
// from a background goroutine, so a slow broker never blocks sample decoding.
// It stops when ctx is cancelled.
func StartPublisher(ctx context.Context, c *autopaho.ConnectionManager) chan<- []byte {
	queue := make(chan []byte, publishQueue)

	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case payload := <-queue:
				if _, err := c.Publish(ctx, &paho.Publish{QoS: 1, Topic: Topic, Payload: payload}); err != nil && ctx.Err() == nil {
					log.Printf("MQTT|publish|error|%s", err)
				}
			}
		}
	}()

	return queue
}
