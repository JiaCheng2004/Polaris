package integration

import (
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/servicetest"
	"github.com/JiaCheng2004/Polaris/internal/store"
	"github.com/JiaCheng2004/Polaris/internal/store/postgres"
	"github.com/JiaCheng2004/Polaris/internal/store/storetest"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
)

func TestPostgresStore(t *testing.T) {
	storetest.Run(t, productionStore)
}

func TestPostgresEvaluationStore(t *testing.T) {
	storetest.Run(t, evaluationStore)
	storetest.RunEvaluation(t, evaluationStore)
}

func TestPostgresEvaluationUpgrade(t *testing.T) {
	database, pool := emptyEvaluationStore(t)
	execute(t, pool, storetest.OldSchema)
	storetest.CheckUpgrade(t, database, stdlib.OpenDBFromPool(pool))
}

// productionStore uses the tables of the durable schema. The results must not
// depend on the time zone of the database.
func productionStore(t *testing.T) storetest.Fixture {
	t.Helper()
	pool := productionPool(t, inTimeZone("America/Los_Angeles"))
	owner := seedTenant(t, pool)
	return storetest.Fixture{
		Store: storeOnPool(t, pool), DB: stdlib.OpenDBFromPool(pool),
		OrganizationID: owner.organizationID, ProjectID: owner.projectID, OtherProjectID: owner.otherProjectID,
		PrincipalID: seedServiceAccount(t, pool, owner),
	}
}

func storeOnPool(t *testing.T, pool *pgxpool.Pool) *postgres.Store {
	t.Helper()
	database, err := postgres.NewFromPool(pool)
	if err != nil {
		t.Fatal(err)
	}
	return database
}

// evaluationStore uses the tables that the store creates itself.
func evaluationStore(t *testing.T) storetest.Fixture {
	t.Helper()
	database, pool := emptyEvaluationStore(t)
	if err := database.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, project := range []string{"project", "other"} {
		if err := database.CreateProject(t.Context(), store.Project{ID: project, Name: project}); err != nil {
			t.Fatal(err)
		}
	}
	return storetest.Fixture{Store: database, DB: stdlib.OpenDBFromPool(pool), ProjectID: "project", OtherProjectID: "other"}
}

func emptyEvaluationStore(t *testing.T) (*postgres.Store, *pgxpool.Pool) {
	t.Helper()
	pool := isolatedPostgresPool(t, inTimeZone("America/Los_Angeles"))
	schema := pool.Config().ConnConfig.RuntimeParams["search_path"]
	database, err := postgres.New(config.StoreConfig{
		DSN: servicetest.Address(t, servicetest.Postgres) + "&timezone=Asia/Tokyo&search_path=" + schema, MaxConnections: 8,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	return database, pool
}
