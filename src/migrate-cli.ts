import { runMigrations } from "./migrate.js";

runMigrations()
  .then(() => {
    console.error("Migrations applied");
    process.exit(0);
  })
  .catch((err) => {
    console.error("Migration failed", err);
    process.exit(1);
  });
