// Package datastore provides mongo implementation for store to keep and access rules
package datastore

import (
	"context"
	"errors"
	"fmt"
	"time"

	log "github.com/go-pkgz/lgr"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// MongoServer top level mongo ops
type MongoServer struct {
	client *mongo.Client
	dbName string
}

// pingTimeout limits the server check in New; a var so tests can shorten it
var pingTimeout = 5 * time.Second

// New connects to the mongo server and checks that it answers
func New(connectionURI, dbName string, delay time.Duration) (*MongoServer, error) {
	log.Printf("[INFO] connect to mongo server with db=%s, delay=%s", dbName, delay)
	if delay > 0 {
		log.Printf("[DEBUG] initial mongo delay=%s", delay)
		time.Sleep(delay)
	}
	if connectionURI == "" {
		return nil, errors.New("env MONGO_URI not defined and --mongo not passed")
	}

	client, err := mongo.Connect(options.Client().ApplyURI(connectionURI))
	if err != nil {
		return nil, err
	}

	// Connect doesn't reach the server, so a wrong host or password would surface only as missing rules later
	ctx, cancel := context.WithTimeout(context.Background(), pingTimeout)
	defer cancel()
	if err = client.Ping(ctx, nil); err != nil {
		if dErr := client.Disconnect(context.Background()); dErr != nil {
			log.Printf("[WARN] can't disconnect from mongo, %v", dErr)
		}
		return nil, fmt.Errorf("ping mongo: %w", err)
	}

	return &MongoServer{client: client, dbName: dbName}, nil
}

// Stores contains all DAO instances
type Stores struct {
	Rules     RulesDAO
	Summaries SummariesDAO
}

// GetStores initialize collections and make indexes
func (m *MongoServer) GetStores() Stores {
	rIndexes := []mongo.IndexModel{
		{Keys: bson.D{{Key: fieldEnabled, Value: 1}, {Key: fieldDomain, Value: 1}}},
		{Keys: bson.D{{Key: "user", Value: 1}, {Key: fieldDomain, Value: 1}, {Key: fieldEnabled, Value: 1}}},
		{Keys: bson.D{{Key: fieldDomain, Value: 1}, {Key: "match_urls", Value: 1}}},
	}

	sIndexes := []mongo.IndexModel{
		{Keys: bson.D{{Key: fieldExpiresAt, Value: 1}}, Options: options.Index().SetExpireAfterSeconds(0)},
	}

	return Stores{
		Rules:     RulesDAO{Collection: m.collection("rules", rIndexes)},
		Summaries: SummariesDAO{Collection: m.collection("summaries", sIndexes)},
	}
}

// collection makes collection with indexes
func (m *MongoServer) collection(collection string, indexes []mongo.IndexModel) *mongo.Collection {
	log.Printf("[INFO] create collection %s.%s", m.dbName, collection)
	coll := m.client.Database(m.dbName).Collection(collection)

	if _, err := coll.Indexes().CreateMany(context.Background(), indexes); err != nil {
		log.Printf("[WARN] can't ensure indexes=%v, error=%v", indexes, err)
	}
	return coll
}
