---
date: 2026-12-10
---
## A separate database role for the running services

You can now run the platform with two PostgreSQL roles. The owner role runs the migrations and creates the schema of a new project. The app role runs every service and can read and write data, but cannot create, change or drop a table. A compromised service then cannot change the database structure. Set `postgresql.ownerExistingSecret` in the chart to turn it on. An install without it keeps one role, as before. See [Deploy from scratch: An owner role and an app role](/deployment/from-scratch#an-owner-role-and-an-app-role-recommended).
