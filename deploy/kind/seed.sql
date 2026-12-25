-- What a DeepWiki generation needs in the database, on top of what
-- elitea-migrate creates. Everything here is the reduced form of the fixtures
-- apps/elitea-web/scripts/e2e-stack.sh seeds for the DeepWiki journeys; read
-- that file for the reasoning behind each row.
--
-- It runs AFTER the install, on the converted database (ADR-0068), behind
-- apps/elitea-web/scripts/lib/e2e-seed-prelude.sql (kind-stack.sh puts the
-- prelude in front). It uses the "Default Project" that the installation
-- creates: a fresh install gives it a random GUID, so it is read by name
-- (:'default_project') and its tenant schema is p_ and the 32 digits of the GUID.
-- The public project is created here with the fixed GUID of test number 99,
-- the one kind-stack.sh gives the chart as ELITEA_AI_PROJECT_ID.
--
-- Seeded objects keep their old numbers as the number of their test GUID:
-- toolkit 9002 is pg_temp.e2e_guid(9002), and kind-stack.sh reads the same
-- formula (test_guid). The repository credential is configuration
-- pg_temp.e2e_guid(9010).

SELECT 'p_' || replace(:'default_project', '-', '') AS default_schema,
       'project-' || :'default_project' AS vault_id \gset

-- ── The public project ───────────────────────────────────────────────────────
INSERT INTO centry.project (id, name, owner_id, keycloak_groups, create_success, suspended)
VALUES (pg_temp.e2e_guid(99), 'kind-public', :'first_user'::uuid, '{}', true, false)
ON CONFLICT (id) DO NOTHING;
SELECT create_tenant_schema('p_' || replace(pg_temp.e2e_guid(99)::text, '-', ''))
WHERE NOT EXISTS (SELECT 1 FROM information_schema.schemata
                  WHERE schema_name = 'p_' || replace(pg_temp.e2e_guid(99)::text, '-', ''));

-- ── The centry vaults ────────────────────────────────────────────────────────
-- The facade resolves the code toolkit's credential THROUGH the project vault
-- before the request reaches the provider (ADR-0022 decision 6). A project
-- with no vault rows fails the whole resolve, which on the API is a 503 on
-- every generate. The blobs are Fernet and psql cannot mint them, so these are
-- the same deterministic, non-secret test blobs e2e-stack.sh writes: a fixed
-- key over an EMPTY vault.
INSERT INTO centry.secrets_key (id, data) VALUES
    ('admin', '\x6f4b47696f36536c7071656f71617172724b32757237437873724f3074626133754c6d36753779397672383d'::bytea),
    (:'vault_id', '\x45424553457851564668635947526f62484230654879416849694d6b4a53596e4b436b714b7977744c69383d'::bytea)
ON CONFLICT (id) DO UPDATE SET data = EXCLUDED.data;

INSERT INTO centry.secrets_data (id, data) VALUES
    ('admin', '\x674141414141426f6d544b4141414543417751464267634943516f4c4441304f44795765516b54395f515053716d754d506d585f5855576e6d566257494b58314e4d596146712d62386d6f67337145556e76336642595252484135475a666278576974436943364e764b37616c4d4f365346505558364277714c4672714546357146314b424a384d35723667426843363361625648764c32344a6d75705a434e49546c4c53674635725357726e4f333169386b4d506f4e686a4839704444333146784374726c645f4779635f6132713356735446756562786a614b313831664152715065535f5a553034776578617a74426b7a4458427977456f306e4b367a7449625f527851654c655353327a4971594c6e435a6a494b794743786e645267694968436c776874493132424f73487059774942653755527444515a772d307671617a4538706e4c4e7a45464f4c37384d527459717454392d352d37596b6a6b4864673d3d'::bytea),
    (:'vault_id', '\x674141414141426f6d544b4141414543417751464267634943516f4c4441304f447738384e6179597230503157334c364279534e5257346647764e5f6778596831726f472d386d646b77547a5155666a42735a785366694a62304f35726a4b2d455a707971362d5436704c7252674a4c6851395935376753595546446955383237486a36634473756a4b2d78'::bytea)
ON CONFLICT (id) DO UPDATE SET data = EXCLUDED.data;

-- ── The wiki toolkit ─────────────────────────────────────────────────────────
-- `type = 'wikis'` is the provider's own toolkit name lowercased, which is how
-- the SPI path /tools/{toolkit}/{tool}/invoke addresses it. `code_toolkit`
-- names the configuration row below; the facade REQUIRES it and refuses a
-- generate without one.
INSERT INTO :"default_schema".elitea_tools (id, name, type, description, owner_id, author_id, settings)
VALUES (
    pg_temp.e2e_guid(9002),
    'Kind Generated Wiki',
    'wikis',
    'Seeded by deploy/kind/kind-stack.sh for the DeepWiki generation check',
    :'default_project'::uuid,
    :'first_user'::uuid,
    '{"repository": "acme/e2e-generated", "branch": "main",
      "llm_model": "gpt-4o-mini", "code_toolkit": "00000000-0000-4000-8000-000000009010"}'::jsonb
)
ON CONFLICT (id) DO UPDATE
    SET type = EXCLUDED.type, name = EXCLUDED.name, settings = EXCLUDED.settings;

-- The repository toolkit `code_toolkit` names. The token is a literal, not a
-- {{secret.NAME}} reference: the fixture runner never clones, so nothing ever
-- presents it to GitHub.
INSERT INTO :"default_schema".configuration
    (id, project_id, elitea_title, type, section, data, meta, shared, status_ok, source, created_at, updated_at)
VALUES
    (pg_temp.e2e_guid(9010), :'default_project'::uuid, 'kind-github', 'github', 'toolkits',
     '{"base_url":"https://api.github.com","access_token":"kind-not-a-real-token"}',
     '{}', false, true, 'user', NOW(), NOW())
ON CONFLICT (id) DO UPDATE
    SET type = EXCLUDED.type, section = EXCLUDED.section, data = EXCLUDED.data, updated_at = NOW();

-- ── The bucket the provider uploads into ─────────────────────────────────────
-- The artifacts surface refuses every object route for a bucket with no row
-- (requireBucket), so without this the upload — and the listing that proves it
-- landed — answer 404.
INSERT INTO elitea_storage.buckets (project_id, name, display_name, bucket_type)
VALUES (:'default_project'::uuid, 'wiki-artifacts', 'Wiki artifacts', 'local')
ON CONFLICT (project_id, name) WHERE deleted_at IS NULL DO NOTHING;

-- ── The caller's project membership ─────────────────────────────────────────
-- internal/infra/legacyrbac/postgres.go resolves a PROJECT permission from
-- auth_core__project_user_role and nothing else: a global role grants nothing
-- inside a project. Without a membership row the dev user is not a member of
-- the default project and every facade call answers 403 "insufficient permissions".
--
-- Shared migration 0111 gives the default project the roles a provisioned project
-- gets — admin, editor, viewer and system — so the INSERT below usually
-- writes nothing. It stays for the database 0111 skips: 0111 seeds the roles
-- only when centry.project already holds id 1 when it runs.
--
-- The MEMBERSHIP is what this file still owns. 0111 creates roles and makes
-- nobody a member of anything.
-- DELIBERATELY WITHOUT auth_core__project_role_permission ROWS: the resolver
-- falls back to the CENTRAL matrix for a project role that carries no
-- overrides, and the central matrix is where shared migration 0106 grants
-- models.applications.deepwiki.read and .generate. Writing overrides here
-- would replace that whole matrix with whatever this file happened to list —
-- the freeze-out 0106's own comment warns about.
INSERT INTO auth_core__project_role (project_id, name) VALUES
    (:'default_project'::uuid, 'admin'), (:'default_project'::uuid, 'editor'), (:'default_project'::uuid, 'viewer')
ON CONFLICT (project_id, name) DO NOTHING;

INSERT INTO auth_core__project_user_role (project_id, user_id, role_id)
SELECT :'default_project'::uuid, :'first_user'::uuid, r.id
FROM auth_core__project_role r
WHERE r.project_id = :'default_project'::uuid AND r.name = 'admin'
ON CONFLICT (project_id, user_id, role_id) DO NOTHING;

-- ── The credential `verify` authenticates with ───────────────────────────────
-- A personal access token for the dev user 001_initial.sql seeds. The row is
-- the credential, in the v2 format (issue 3523): the bearer is
-- `elitea_pat_<lookup_no>_<secret>` and the row stores only the SHA-256 of the 32
-- secret bytes, which authsvc.LocalValidator looks up and compares. The secret
-- is the fixed 32-byte fixture below, which kind-stack.sh `verify` rebuilds;
-- this throwaway cluster is the only place it authenticates. `expires` NULL
-- means no expiry, which the validator's query accepts.
INSERT INTO public.auth_core__token (id, uuid, expires, user_id, name, secret_hash)
SELECT '4b1d0000-0000-4000-8000-00000000d0c5', '4b1d0000-0000-4000-8000-00000000d0c5', NULL, :'first_user'::uuid, 'kind-verify',
       sha256('kind-verify-fixture-secret-00001'::bytea)
WHERE NOT EXISTS (
    SELECT 1 FROM public.auth_core__token
    WHERE uuid = '4b1d0000-0000-4000-8000-00000000d0c5'
);
-- A cluster seeded by an earlier script holds this row in the legacy format;
-- give it the secret hash.
UPDATE public.auth_core__token
SET secret_hash = sha256('kind-verify-fixture-secret-00001'::bytea)
WHERE uuid = '4b1d0000-0000-4000-8000-00000000d0c5' AND secret_hash IS NULL;
