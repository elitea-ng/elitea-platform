/**
 * GENERATED FILE: do not edit. Regenerate with `npm run contract:gen`.
 *
 * Types derived from services/elitea-main/api/openapi/v2.yaml (this repository), pruned to
 * contract/client-operations.json. scripts/check-generated-client.mjs fails when it is stale.
 *
 * client contract:    2.10
 * operations sha256:  896e83234a5d550ab01462378f0420a72f5c553f8749eede1bed67eb1962a346
 */
export interface paths {
    "/.well-known/elitea-client": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        /**
         * Public discovery document for clients
         * @description What a client given only a deployment's origin needs before it signs
         *     in (ADR-0025 decision 1): the server version (`major.minor`), the
         *     client contract version, the deployment kind, the brand's display
         *     name and pack URL, the native authorization endpoints (`null` while
         *     no native client is registered), the public client policy and the
         *     minimum client version per registered client id. It discloses nothing
         *     the deployment's login page does not.
         *
         *     Caching: strong `ETag` (hash of the body), `Cache-Control: no-cache`
         *     (the body follows database state), `If-None-Match` answers 304. When
         *     the deployment has no configured public origin the URLs are built
         *     from the request's Host and the response carries
         *     `Vary: Host, X-Forwarded-Proto`. A failing source answers 503
         *     `no-store` rather than a document that would wrongly say "no native
         *     sign-in".
         */
        get: operations["getClientDiscovery"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/agent_media/{project_id}/{file}": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description <sha256 hex>.<ext>, ext one of png, jpg, webp, svg, mp4, webm */
                file: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        /**
         * Download one avatar pack media file
         * @description Immutable for a year. A `Range` request answers 206, as a <video> element asks. Client contract 1.46: a native client downloads the pack media `persona.avatar_pack` names through this route. It is root-mounted with no credential, so the X-Client-Version gate never judges it (like getBrandingPackJSON) and it never answers 426.
         */
        get: operations["getAgentMedia"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/artifacts/objects/{projectID}/{bucket}": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                bucket: string;
                projectID: string;
            };
            cookie?: never;
        };
        /** List objects in a bucket */
        get: operations["listObjects"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/artifacts/objects/{projectID}/{bucket}/{key}": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                bucket: string;
                /** @description May itself contain `/` characters. */
                key: string;
                projectID: string;
            };
            cookie?: never;
        };
        /** Download an object, with optional byte-range support */
        get: operations["downloadObject"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/auth/native/devices": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        /**
         * List the caller's native devices
         * @description The caller's own device sessions (refresh-token families, ADR-0025
         *     decision 4), newest first. `current` marks the device whose token
         *     authenticated this request. Revoked devices are listed only with
         *     `include_revoked=true`. Answers 404 while no native client is
         *     registered. NOTE(W2): internal/api/nativeauth/devices.go:90.
         */
        get: operations["listNativeDevices"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/auth/native/devices/{device_id}": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                device_id: string;
            };
            cookie?: never;
        };
        get?: never;
        put?: never;
        post?: never;
        /**
         * Revoke one of the caller's native devices
         * @description Revokes the device session (reason `user`). Another user's device, or
         *     an unknown id, is a 404, so ownership is not disclosed. Revoking the
         *     device in use is allowed; its next call answers `device_revoked`.
         *     NOTE(W2): internal/api/nativeauth/devices.go:114.
         */
        delete: operations["revokeNativeDevice"];
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/auth/native/revoke": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get?: never;
        put?: never;
        /**
         * Revoke a native device session (RFC 7009)
         * @description Revokes the WHOLE device session (refresh-token family) the presented
         *     refresh or access token belongs to (reason `signed_out`). An unknown or
         *     already-revoked token, or one for another client, also answers 200 with
         *     no body, so the answer reveals nothing. Form body: `token`,
         *     `client_id`, optional `token_type_hint`. Answers 404 while no native
         *     client is registered. NOTE(W2): internal/api/nativeauth/token.go:277.
         */
        post: operations["revokeNativeToken"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/auth/native/token": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get?: never;
        put?: never;
        /**
         * Exchange a native authorization code or refresh token
         * @description The token endpoint for registered native PUBLIC clients (RFC 6749
         *     section 4.1.3 and 6, ADR-0025 decision 3). No client authentication:
         *     `client_id` is in the body and an `Authorization` header is refused.
         *     The body is `application/x-www-form-urlencoded` (at most 8 KiB) and no
         *     parameter may repeat.
         *
         *     `grant_type=authorization_code` takes `code`, `redirect_uri`,
         *     `client_id` and `code_verifier` (PKCE S256). A code is single-use; a
         *     replayed code revokes the device session it produced.
         *     `grant_type=refresh_token` takes `refresh_token`, `client_id` and an
         *     optional `client_version`. The refresh token rotates on every use.
         *     Presenting the IMMEDIATELY previous refresh token again within the
         *     re-delivery window (default 30 seconds) returns the SAME new pair; any
         *     other reuse revokes the whole device session.
         *
         *     Errors are RFC 6749 section 5.2 JSON. A revoked, expired, deactivated
         *     or reused device session answers 401 with the flat
         *     `{"error":"device_revoked"}` body (the client wipes its local data);
         *     clients must persist the new pair before using it and serialise
         *     refreshes. Failures are rate limited per
         *     (client, address) and per address (429 with Retry-After). Answers 404
         *     while no native client is registered.
         *
         *     A client states its version in `X-Client-Version` (a refresh grant's
         *     `client_version` is used when the header is absent and it parses).
         *     Below the minimum for `client_id` the endpoint answers 426 BEFORE the
         *     code or refresh token is consumed, so the same credential works once
         *     the app is updated. Every 200 of an `app` client carries the full
         *     `client_policy`.
         *
         *     A client of the kind `mcp` (ADR-0064) sends `resource` on both grants
         *     and gets `scope` back. A refusal of the audience or of the person does
         *     not consume the code or the refresh token.
         *     NOTE(W2): internal/api/nativeauth/token.go:47.
         */
        post: operations["exchangeNativeToken"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/auth/permissions/prompt_lib/{project_id}": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        /**
         * List permissions for a project (authenticated)
         * @description NOTE(W2): PLAIN ARRAY of {name, enabled} — static defaults today,
         *     internal/api/v2/eliteacore/handler.go:2993-3018; [] when the request
         *     carries no user identity.
         */
        get: operations["permissionList"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/branding/pack.json": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        /**
         * The resolved brand pack as JSON, with absolute references
         * @description Serves the same resolved brand pack as `GET /branding/bootstrap.js`
         *     (one resolver), as JSON, with every same-origin reference
         *     (`assets.*`, `typography.fontFaces[].url`, `product.docsUrl`) made
         *     absolute against the deployment's public origin (`DEPLOYMENT_URL`).
         *     Unauthenticated by design: a native client brands its sign-in screen
         *     with it.
         *
         *     On a deployment with no brand pack of its own the response is the
         *     product default pack (200), and `X-Elitea-Brand-Layers` says
         *     `default`. That header lists the contributing layers bottom first:
         *     `default` or `file`, then `db` when the admin Branding section
         *     contributed.
         *
         *     Caching follows bootstrap.js, with pack.json's OWN entity tag: the
         *     strong `ETag` is the hash of this response body (which carries the
         *     public origin and, unbranded, the product default, neither of which
         *     is in bootstrap.js's tag); `no-cache` on the bare URL;
         *     `public, max-age=31536000, immutable` when `?v=` equals the current
         *     ETag value; a stale `?v=` answers 302 to the current URL;
         *     `If-None-Match` answers 304. When the deployment has no configured
         *     public origin the absolute URLs are built from the request's Host,
         *     the response carries `Vary: Host, X-Forwarded-Proto`, and it is
         *     never immutable.
         */
        get: operations["getBrandingPackJSON"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/configurations/configurations/{project_id}": {
        parameters: {
            query?: {
                /** @description Adds the `shared` block, read from the PUBLIC project's schema and never from the caller's own. Without a configured public project the block stays empty. That is the honest answer: the caller's own schema is a wrong answer, not a fallback. */
                include_shared?: boolean;
                /** @description Page size. The default is 20 and the clamp is 200. */
                limit?: number;
                offset?: number;
                /** @description Label search. A value longer than 1024 characters is refused with 400. It is not truncated. */
                query?: string;
                /** @description Repeatable. The client fires ONE request per section, and this filter used to be ignored: every section received the whole table, so one credential rendered under all seven headings. */
                section?: string[];
                shared_limit?: number;
                shared_offset?: number;
                sort_by?: string;
                sort_order?: "asc" | "desc";
                /** @description Repeatable credential-type filter, for example `sharepoint`. */
                type?: string[];
            };
            header?: never;
            path: {
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        /**
         * List a project's stored credentials and integrations
         * @description NOTE(W2): internal/api/v2/configurations/handler.go, List
         *     (compatibility) and internal/application/configurations/crud.go
         *     (reviewed). The page carries every row the project OWNS, shared or
         *     not. The old `shared = false` predicate hid a shared credential from
         *     its own project.
         *
         *     A project whose tenant schema does not exist yet answers 200 with an
         *     empty page. Every OTHER database error answers 500. An empty page
         *     reports a timeout as a project that holds no credentials, and the user
         *     then creates a credential that already exists.
         *
         *     The app calls this through a hand-written client today
         *     (apps/elitea-web/src/features/credentials/api/configurations.ts). It is
         *     described here so a generated client exists to migrate onto.
         */
        get: operations["listConfigurations"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/configurations/models/{project_id}": {
        parameters: {
            query?: {
                include_shared?: boolean;
                section?: string;
            };
            header?: never;
            path: {
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        /**
         * List the models a project can select
         * @description NOTE(W2): internal/api/v2/configurations/handler.go, ListModels
         *     (compatibility) and internal/application/configurations/models.go
         *     (reviewed). The compatibility handler reads the five model rows of the
         *     tenant `configuration` table: llm_model, embedding_model, asr_model,
         *     tts_model and image_generation_model. It reads at most 1000 rows.
         *
         *     THE ROWS CARRY NO SERVER-ASSIGNED `id` ON THE REVIEWED ROUTE. The
         *     shipped client synthesises one from `project_id` and `name`
         *     (apps/elitea-web/src/features/credentials/api/configurationConnections.ts,
         *     withModelId). Do not read `id` as an identifier the server assigned.
         *
         *     The app calls this through a hand-written client today, and four
         *     separate slices re-derived that client independently. It is described
         *     here so one generated client replaces all four.
         *
         *     Client contract 1.9: the desktop app reads
         *     `?section=embedding&include_shared=true` to offer the project's
         *     embedding models for its workspace index (each item's `name` is the
         *     model a `/llm/v1/embeddings` request names).
         */
        get: operations["listConfigurationModels"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/elitea_core/agent_memory_opt_out/prompt_lib/{project_id}/{application_id}": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                application_id: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        get?: never;
        /**
         * Turn "remember things about me" off or on for an agent
         * @description opted_out true deletes what the agent holds about the caller and stops it writing more; false lets it remember again. Requires `models.applications.memory.list`.
         */
        put: operations["setAgentMemoryOptOut"];
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/elitea_core/agent_memory/prompt_lib/{project_id}/{application_id}": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                application_id: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        /**
         * List an agent's memory entries
         * @description The agent's own memory in this project (ADR-0050 decision 1b), pinned first, then newest. An entry about another person is listed only for that person and the agent's managers (an owner or a holder of `models.applications.memory.update`). Requires `models.applications.memory.list`.
         */
        get: operations["listAgentMemory"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/elitea_core/agent_memory/prompt_lib/{project_id}/{application_id}/{entry_id}": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                application_id: string;
                entry_id: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        get?: never;
        put?: never;
        post?: never;
        /**
         * Delete one memory entry
         * @description A manager with ownership or `models.applications.memory.delete` deletes any entry; anyone deletes an entry about themself. Requires `models.applications.memory.list`.
         */
        delete: operations["deleteAgentMemoryEntry"];
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/elitea_core/agent_workforce/prompt_lib/{project_id}/agents/{application_id}": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                application_id: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        /**
         * Read an agent's workforce state and latest scorecard
         * @description The agent's place on the dismissal ladder (ADR-0050 decision 5g): whether it is under review (watch), suspended, retired (and until when it can be reinstated) or deleted, its owners, legal hold, whether it is a workforce manager, its latest daily scorecard, and whether the caller manages agents here or owns the agent. Requires `models.applications.applications.list`. The mobile app reads it for the probation badge of an automatically hired agent (contract 1.56).
         */
        get: operations["getAgentWorkforce"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/elitea_core/agent_workforce/prompt_lib/{project_id}/proposals": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        /**
         * List workforce proposals
         * @description The project's workforce proposals, newest first: open ones (proposed or asked_owner) unless status names proposed, asked_owner, approved, rejected or all. application_id narrows them to one agent. kind picks the ladder's dismiss and demote (the default) or the Marketplace's hire_listing and feedback_report (ADR-0051 decision 6). Requires `models.applications.applications.list`. The mobile app reads the Marketplace kinds, read-only (contract 1.56).
         */
        get: operations["listAgentWorkforceProposals"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/elitea_core/application_skills/prompt_lib/{project_id}/{app_version_id}": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                app_version_id: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        /**
         * List skills attached to an agent version
         * @description Returns only the skills attached to app_version_id, read from
         *     entity_skill_mapping.
         *
         *     NOTE(#367): this route used to point at the project skills List
         *     handler, which never read app_version_id and answered with every
         *     skill in the project, at 200. The five published keys are unchanged —
         *     a client sees the same shape and different, correct contents. A
         *     malformed app_version_id is now refused with 400 instead of being
         *     coerced.
         *
         *     NOTE(issue 621): the response schema is ApplicationSkillsList, not
         *     SkillsList. It is SkillsList plus the `skills` and `max_skills` keys
         *     the reviewed handler also emits (issue 395). SkillsList itself stays
         *     as it is, because the project-skills List operation shares it and
         *     emits neither key.
         */
        get: operations["listApplicationSkills"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/elitea_core/application/prompt_lib/{project_id}/{application_id}": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                application_id: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        /**
         * Retrieve full application details
         * @description NOTE(W2): internal/api/v2/applications/handler.go:110-139.
         */
        get: operations["getApplication"];
        put?: never;
        post?: never;
        /**
         * Remove an application and all associated versions
         * @description NOTE(W2): internal/api/v2/applications/handler.go:625-668 — 204 with
         *     no body on success (also when already gone); 400 {"error": ...} when
         *     a published/embedded version exists (:639-644).
         */
        delete: operations["deleteApplication"];
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/elitea_core/application/prompt_lib/{project_id}/{id}": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                id: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        get?: never;
        /**
         * Update top-level application metadata
         * @description NOTE(W2): internal/api/v2/applications/handler.go:486-613 — responds
         *     201 (writeJSON StatusCreated at :612), not 200.
         */
        put: operations["editApplication"];
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/elitea_core/applications/prompt_lib/{project_id}": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        /**
         * List applications for a project
         * @description NOTE(W2): internal/api/v2/applications/handler.go:83-119 — the
         *     response is the domain ListResponse (types.go:105-111). The handler
         *     also reads query/search, tags, folder_id, agents_type.
         */
        get: operations["listApplications"];
        put?: never;
        /**
         * Create a new application shell
         * @description NOTE(W2): internal/api/v2/applications/handler.go:345-479 — responds
         *     201 (not 200) with the created shell; versions[0] in the body seeds
         *     the first version.
         */
        post: operations["createApplication"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/elitea_core/attachments/prompt_lib/{project_id}/{conversation_id}": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description The conversation UUID. Any other text is refused with 400: the file is stored as `{conversation_uuid}/{file name}`. */
                conversation_id: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        get?: never;
        put?: never;
        /**
         * Upload a file to attach to the next chat message
         * @description `multipart/form-data` with the bytes in `file`. A small file is one
         *     request (201). A large one is split into chunks sent with the same
         *     `file_id` and `file_name` and their `chunk_index`/`total_chunks`;
         *     every chunk but the last answers 202, the last answers 201 with the
         *     assembled file. Send the returned `filepath` in the chat send's
         *     `payload.attachments`. Size limits are the project's storage policy
         *     (images and documents have separate ceilings); one chunk is at most a
         *     few MB.
         *
         *     Client contract 1.13: a name already stored in this conversation is
         *     never overwritten. The file is stored under a numbered name instead:
         *     the number after the highest one the conversation holds for that name
         *     (`photo.jpg`, then `photo (1).jpg`, `photo (2).jpg`, …; the number goes
         *     before the extension), and two concurrent uploads of one name always
         *     get two different names, the loser of a race possibly a random
         *     suffix such as `photo (3f9c01ab).jpg`. However many files of one name
         *     a conversation holds, the upload is never refused for it. Always send
         *     the returned `filepath`, never one built from the local file name.
         *
         *     Client contract 1.14: a stored document's text is extracted in the
         *     background as soon as it is uploaded, so the first turn that carries
         *     it does not wait for the extraction. This never delays or fails the
         *     upload. A file uploaded and never sent can be removed with
         *     deleteConversationAttachment.
         */
        post: operations["uploadConversationAttachment"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/elitea_core/attachments/prompt_lib/{project_id}/{conversation_id}/{name}": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description The conversation UUID (any other text is a 400), as in the attachment's `filepath`. */
                conversation_id: string;
                /** @description The file name: the last segment of the attachment's `filepath` (`/{bucket}/{conversation_uuid}/{name}`), percent-encoded. A name with a slash, a backslash, `..` or a control character is a 400. */
                name: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        /**
         * Download one file that was attached in a conversation
         * @description Needs `models.chat.conversation.details` and access to the
         *     conversation — the same as getConversation. A caller who cannot see
         *     the conversation gets 404, as for a file that does not exist. The
         *     bucket is the project's chat attachment bucket; the client never
         *     names it. HEAD answers the same headers without the body.
         *
         *     The answer is always a download: `Content-Disposition: attachment`
         *     (with an RFC 5987 `filename*`), `X-Content-Type-Options: nosniff`,
         *     `Content-Security-Policy: sandbox` and
         *     `Cache-Control: private, no-store`. `Content-Type` is the recorded
         *     type only when the file's first bytes agree with it; an active type
         *     (HTML, SVG, XML, script) or a disagreement is
         *     `application/octet-stream`. One `Range` (`bytes=a-b`, `bytes=a-` or
         *     `bytes=-n`) answers 206; `If-None-Match` with the `ETag` answers 304.
         *     NOTE(W2): internal/api/v2/conversations/attachment_download.go:59
         *     (`DownloadAttachment`).
         */
        get: operations["downloadConversationAttachment"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/elitea_core/continue_predict/prompt_lib/{project_id}/{conversation_id}": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description The conversation UUID; must equal the body's `conversation_uuid`. */
                conversation_id: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        get?: never;
        put?: never;
        /**
         * Resume a paused turn (human decision, tool authorization, output limit)
         * @description Answers a pause the event stream announced and starts the turn's
         *     continuation, answering like the send with a new `events_url`.
         *     `execution_contract`:
         *     - `agent.continue.hitl.v1` — a human-in-the-loop decision
         *       (`hitl_resume: true` plus `hitl_action`/`hitl_value`, or
         *       `hitl_decisions` for a multi-pause frame);
         *     - `agent.continue.authorization.v1` — a toolkit/MCP authorization
         *       answer (`authorization_request_id` + `authorization_action`, or
         *       batched `hitl_decisions`);
         *     - `agent.continue.output-limit.v1` — continue an answer cut at the
         *       model's output limit (`message_id` only).
         *     A pause that was already answered is a 409 with
         *     `agent_hitl_already_resolved`, `agent_authorization_already_resolved`
         *     or `agent_output_limit_already_resolved` and `retryable: false`:
         *     refresh the transcript instead of retrying.
         *
         *     The existing static continuation contract uses agent.continue.static.v1 with the exact original pause identity.
         */
        post: operations["continueChatExecution"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/elitea_core/conversation_archive/prompt_lib/{project_id}/{conversation_id}": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description The conversation's id. */
                conversation_id: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        get?: never;
        /**
         * Archive a conversation in its project
         * @description Client contract 1.10. Archives the conversation in its project. The
         *     archive is shared by the project, as the conversation pin is: one
         *     archive per conversation, and every member's default conversation
         *     list leaves it out. The list row names who archived it
         *     (`archived_by`) and when (`archived_at`). The archive does not change
         *     the conversation. It stays open by id, it keeps its project pin, and
         *     new turns work as before.
         *
         *     Needs `models.chat.conversation.edit`, because an archive changes
         *     every member's default list (a default-mode viewer does not hold
         *     it), and access to the conversation itself (the chat authority's
         *     detail rule, the same one the conversation pin passes). A
         *     conversation the caller cannot see
         *     answers 404 and archives nothing. A repeated request succeeds and
         *     keeps the FIRST archive: its `archived_by` and `archived_at` do not
         *     change, and nothing is re-delivered.
         *
         *     The archive re-delivers the conversation's list row, with
         *     `is_archived: true`, in the `changes_since` delta of every member who
         *     can see the conversation. It does not change `updated_at`. It writes
         *     no tombstone: a tombstone means a deletion or a loss of access. Only
         *     a delta call without `archived` (a client before contract 1.10) gets
         *     the archived row as an `access_lost` tombstone; see listConversations.
         */
        put: operations["archiveConversation"];
        post?: never;
        /**
         * Unarchive a conversation in its project
         * @description Client contract 1.10. Removes the project's archive of the
         *     conversation, whichever member archived it, as unpinEntity removes a
         *     pin. The conversation is in every member's default conversation list
         *     again. Needs the same access as archiveConversation; a conversation
         *     the caller cannot see answers 404. A repeated request succeeds,
         *     removes nothing and re-delivers nothing.
         *
         *     An unarchive re-delivers the list row, with `is_archived: false`, in
         *     the `changes_since` delta of every member who can see the
         *     conversation.
         */
        delete: operations["unarchiveConversation"];
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/elitea_core/conversation_export/prompt_lib/{project_id}/{conversation_id}": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description The conversation's id. */
                conversation_id: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        /**
         * Download one conversation's transcript as a document
         * @description The rail's row menu offers this as "Export", with one entry per format.
         *     Both answers carry `Content-Disposition: attachment` and a filename
         *     derived from the conversation's own name, so a browser saves the
         *     response rather than rendering it.
         *
         *     The document is the WHOLE transcript, oldest message first, never a
         *     page of it. A conversation with more messages than the server will
         *     assemble in one document is refused with 400 rather than exported
         *     truncated: a partial file that looks complete is the failure this
         *     refusal exists to prevent.
         *
         *     Reading an export needs the same permission as reading the messages
         *     (`models.chat.messages.list`). There is no separate export right.
         */
        get: operations["exportConversation"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/elitea_core/conversation_fork/prompt_lib/{project_id}/{conversation_id}": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description The source conversation's id. */
                conversation_id: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        get?: never;
        put?: never;
        /**
         * Fork a conversation into a new conversation
         * @description Client contract 1.11. Creates a NEW conversation from the history of
         *     the source conversation. With `message_id`, the new conversation holds
         *     the messages up to and including that message (the fork point), and
         *     every later message that belongs to one of them: the replies to a
         *     copied message (its answer, a regenerated or swarm answer) and the
         *     swarm children of a copied answer. Without it, it holds the whole
         *     history.
         *
         *     The copy is one transaction. It copies the message groups, their items
         *     (text, context, attachments, canvases with their versions) and their
         *     trace steps, with new ids, in the same order and with the same
         *     `created_at`; the answer's `forked_messages` maps each copied message
         *     group's UUID to its copy's. It copies the participants with their
         *     per-conversation settings, except the other members: the fork is the
         *     caller's, so another member's questions are copied (still theirs, with
         *     `role` `user`) but that member is not a participant of the fork and
         *     cannot read it. It copies the instructions, `source` and the
         *     conversation settings in `meta`. Attachment files are copied to the new conversation, so a
         *     delete of either conversation leaves the other one readable. It does
         *     NOT copy the pin, the archive, likes and dislikes, a selection, the
         *     folder of another member, or a pending tool approval.
         *
         *     The new conversation belongs to the caller, in the same project, with
         *     the privacy a new conversation of the caller gets. Its name is `name`,
         *     or the source name with " (fork)" added. Its `meta.forked_from` and
         *     the row's `forked_from` name the source conversation and the fork
         *     point. A Local work thread (`source: local_work`) gives a Local work
         *     thread with the same folder settings; the desktop copies its local
         *     turn history itself.
         *
         *     Needs `models.chat.conversations.create` and
         *     `models.chat.conversation.details`, and access to the source
         *     conversation (the chat authority's detail rule). A source the caller
         *     cannot see answers 404. A `message_id` that is not a message of the
         *     source answers 404. A fork point that is still streaming or waits for
         *     a tool approval answers 409 `fork_point_unsettled`, as does a later
         *     reply of the copy that is; without
         *     `message_id`, the newest message is the fork point. An editor Test
         *     conversation answers 409 `fork_not_supported`.
         *
         *     A rewind (`mode: rewind`, issue 1234) is a fork at an answer that
         *     also records what the turns after it tried: `forked_from` names the
         *     mode and the copy's fork point (`cut_message_uuid`), and
         *     getConversation's `forked_from.branch_summary` is the request's
         *     `branch_summary` or, without one, a summary the server builds from
         *     the text of the turns it did not copy. The source is not changed: a
         *     client lists it under the rewound conversation as the earlier
         *     attempt. A Local work thread the cloud executor owns (ADR-0034)
         *     answers 409 `thread_executor_is_cloud`; a fork of more than 1000
         *     message groups answers 413 `fork_too_large`. Nothing is created
         *     when the fork is refused. With `fork_id`, a retry answers the fork
         *     the first request made. The audit trail records
         *     `conversation.fork` or `conversation.rewind`.
         */
        post: operations["forkConversation"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/elitea_core/conversation_name/prompt_lib/{project_id}/{conversation_id}": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description The conversation's id. */
                conversation_id: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        get?: never;
        put?: never;
        /**
         * Name a conversation from its first exchange
         * @description Client contract 1.24. Asks the project's default model for a short
         *     title of the conversation, from its first question and first answer, and renames
         *     the conversation to it. Needs `models.chat.conversation.update` and
         *     access to the conversation, as a rename does. The call is billed to
         *     the caller, like `predict_llm`.
         *
         *     `expected_name` is the name the client gave the conversation (a cut
         *     of the first message). The route renames only while the stored name
         *     is still that one, so it never overwrites a person's own rename: it
         *     reads the name again after the model call. The answer is the name
         *     the conversation has then, and whether this call set it. A
         *     conversation without a question yet keeps its name. Other devices
         *     get the new name through the `changes_since` delta, as with any
         *     rename.
         */
        post: operations["generateConversationName"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/elitea_core/conversation_read/prompt_lib/{project_id}/{conversation_id}": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description The conversation's id. */
                conversation_id: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        get?: never;
        /**
         * Mark a conversation read for the caller
         * @description Client contract 1.12. Moves the CALLER's read marker of the
         *     conversation: up to `message_id`, or up to now without it. The list
         *     rows' `unread` (listConversations and its `changes_since` delta)
         *     compares the newest answer with this marker. A client calls it when
         *     the user opens the conversation, and again when new messages arrive
         *     while the conversation is on screen.
         *
         *     The marker is personal state, so read access is enough: the chat
         *     authority's detail rule (the rule of getConversation) and
         *     `models.chat.conversation.details`. A conversation the caller cannot
         *     see answers 404 and writes nothing. A `message_id` that is not a
         *     message of the conversation answers 404.
         *
         *     The request is idempotent, and the marker never moves back. The read
         *     does not re-deliver the row in the `changes_since` delta of any
         *     member and does not change `updated_at`. The project event stream
         *     sends a `conversation_activity` event with `unread_hint: false` to the
         *     caller's other devices only. A delete of the conversation deletes its
         *     markers. A fork starts read for the member who forked it.
         */
        put: operations["markConversationRead"];
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/elitea_core/conversation_skill_settings/prompt_lib/{project_id}/{conversation_id}": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description The conversation's id. */
                conversation_id: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        get?: never;
        /**
         * Set whether the model may use project skills in a conversation
         * @description Client contract 1.121 (ADR-0050 amendment 3, decisions 3 and 8). Sets
         *     the conversation's "Let the model use project skills", on by default.
         *     Off means every later turn of the conversation gets its pins and picks
         *     only, whichever agent or model answers, the Orchestrator included. On
         *     lets an agent whose version has "Use project skills" on, a model chat
         *     and the Orchestrator get the skill catalogue. The current value is
         *     `model_skills` on listConversationSkills. Needs
         *     `models.chat.conversation.update` and the right to write to the
         *     conversation (a participant), as a pin does. Every change is audited
         *     with the new value. NOTE(W2):
         *     internal/api/v2/conversationskills/settings.go:27 (`UpdateSettings`).
         */
        put: operations["updateConversationSkillSettings"];
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/elitea_core/conversation_skill/prompt_lib/{project_id}/{conversation_id}/{pin_id}": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description The conversation's id. */
                conversation_id: string;
                pin_id: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        get?: never;
        put?: never;
        post?: never;
        /**
         * Remove a pinned skill from a conversation
         * @description Client contract 1.57 (ADR-0050 amendment 1). Removes the pin; the skill
         *     stops applying from the next turn. Needs `models.chat.conversation.update`
         *     and the right to write to the conversation. Audited. NOTE(W2):
         *     internal/api/v2/conversationskills/handler.go:179 (`Unpin`).
         */
        delete: operations["unpinConversationSkill"];
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/elitea_core/conversation_skills/prompt_lib/{project_id}/{conversation_id}": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description The conversation's id. */
                conversation_id: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        /**
         * The skills pinned to a conversation
         * @description Client contract 1.57 (ADR-0050 amendment 1). The skills pinned to the
         *     conversation, oldest first: each is a project skill or a Marketplace
         *     skill listing version. A pin applies to every run of the conversation,
         *     whichever agent or model answers, and is shown apart from the
         *     participants. It is an attachment, never a participant, and grants
         *     nothing. Needs access to the conversation; a conversation the caller
         *     cannot see answers 404. NOTE(W2):
         *     internal/api/v2/conversationskills/handler.go:105 (`List`).
         */
        get: operations["listConversationSkills"];
        put?: never;
        /**
         * Pin a skill to a conversation
         * @description Client contract 1.57 (ADR-0050 amendment 1). Pins a project skill
         *     (`skill_id`) or a Marketplace skill listing version (`listing_id` and
         *     `listing_version_id`); a listing is pinned by reference and nothing is
         *     forked into the project. The text is read when each turn starts, under
         *     the caller's own visibility, so the pin never carries text. Pinning what
         *     is pinned already answers the existing pin with 200. A skill the caller
         *     cannot read, or a listing that is not listed or whose version is yanked
         *     or withdrawn, answers one 404. A conversation holds at most five pins
         *     (409). Needs `models.chat.conversation.update` and the right to write to
         *     the conversation (a participant). Audited. NOTE(W2):
         *     internal/api/v2/conversationskills/handler.go:137 (`Pin`).
         */
        post: operations["pinConversationSkill"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/elitea_core/conversation/prompt_lib/{project_id}/{conversation_id}": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description The conversation's id. */
                conversation_id: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        /**
         * One conversation with its participants
         * @description Needs `models.chat.conversation.details` and access to the
         *     conversation itself (a private conversation is visible only to the
         *     callers the chat authority admits; anyone else gets 403 or 404).
         *     `messages_limit` > 0 embeds the newest message groups in the legacy
         *     projection; a client that keeps a transcript reads the message list
         *     instead.
         */
        get: operations["getConversation"];
        /**
         * Rename a conversation, or change its privacy, folder or settings
         * @description Client contract 1.4. Needs `models.chat.conversation.update` and
         *     access to the conversation itself (the chat authority's detail
         *     rule, the same one the web app's rename passes); a conversation the
         *     caller cannot see answers 404.
         *
         *     The route writes only the keys the body states. A body with `name`
         *     alone renames the conversation and leaves its privacy, folder,
         *     instructions and settings as they are. `name` is trimmed; a name that
         *     is not a string, is blank after trimming, is longer than 256
         *     characters or contains a control character answers 400 and writes
         *     nothing. `null` or an absent `name` does not rename.
         *
         *     A rename reaches the caller's other devices through the
         *     `changes_since` delta of the conversation list (the row comes back
         *     with its new `name` and `updated_at`).
         */
        put: operations["updateConversation"];
        post?: never;
        /**
         * Delete a conversation and its stored attachments
         * @description Removes the conversation, every message group and the bytes of every
         *     attachment its messages carried. A client that syncs sees ONE
         *     `deleted` tombstone for the conversation on the conversation list (no
         *     per-message tombstones). A 500 after the rows are gone means the byte
         *     cleanup failed; the conversation is still deleted.
         */
        delete: operations["deleteConversation"];
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/elitea_core/conversations/prompt_lib/{project_id}": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        /**
         * List conversations, optionally scoped to one participant entity
         * @description Backs the run-history panel (issue #868): entity_name + entity_meta_id
         *     narrow the listing to conversations whose `meta.single_participant`
         *     is that one agent/pipeline (`entity_name=application`) or toolkit/MCP
         *     (`entity_name=toolkit`) — internal/api/v2/conversations/handler.go's
         *     List, registered at router.go's models.chat.conversations.list route.
         *
         *     Hidden (support, DeepWiki and Inventory Ask) conversations are
         *     excluded unless hidden=only. mine=true narrows to the CALLER's own conversations;
         *     with no resolvable caller it answers an empty page rather than
         *     everybody's — see the handler's own comment on why that is a safety
         *     property, not a convenience.
         *
         *     The route also serves POST, createConversation below.
         */
        get: operations["listConversations"];
        put?: never;
        /**
         * Create a conversation
         * @description Creates a conversation owned by the caller, private unless
         *     `is_private: false` is sent, with the caller's personalization and the
         *     project's chat defaults applied. Answers 201 with the stored
         *     conversation; its `id` is the id the chat send and the attachment
         *     upload take.
         */
        post: operations["createConversation"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/elitea_core/delegation_grant/prompt_lib/{project_id}/{application_id}/{grant_id}": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description The caller agent or pipeline of the edge. A grant of another agent answers 404. */
                application_id: string;
                grant_id: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        /**
         * One delegation grant
         * @description Client contract 1.58, ADR-0044 amendment 1. Needs the permission that reads an
         *     agent. NOTE(W2): internal/api/v2/delegationgrants/handler.go:196 (`Get`).
         */
        get: operations["getDelegationGrant"];
        put?: never;
        post?: never;
        /**
         * Revoke a delegation grant
         * @description Client contract 1.58, ADR-0044 amendment 1. Ends an active grant: the edge is
         *     refused again where the caller does not hold what the callee does. This is
         *     what a detach does. A grant already revoked or superseded answers 409. Needs
         *     the permission that edits an agent. Audited. NOTE(W2):
         *     internal/api/v2/delegationgrants/handler.go:328 (`Revoke`).
         */
        delete: operations["revokeDelegationGrant"];
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/elitea_core/delegation_grant/prompt_lib/{project_id}/{application_id}/{grant_id}/approve": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description The caller agent or pipeline of the edge. */
                application_id: string;
                grant_id: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        get?: never;
        put?: never;
        /**
         * Approve a pending delegation grant, or re-approve a stale one
         * @description Client contract 1.58, ADR-0044 amendment 1. An editor of the caller approves a
         *     pending grant, all of it (no body) or only the items they choose (`items`).
         *     They can approve only what they hold access to: each toolkit and each
         *     credential reference of the grant. What they leave out, or do not hold, is
         *     recorded as `omitted`, stays out of the grant, and the callee runs without it.
         *     A data class bound is never left out. Approving a grant does not create a
         *     credential use grant: a governed credential still needs the exact use grant of
         *     the agent that holds the reference. Under the governed profile the grant is
         *     approved through its change request instead, and this answers 409 with the
         *     code `DELEGATION_GOVERNED` and the `change_request_id`. Needs the permission
         *     that edits an agent. Audited. Since 1.62 the grant may also be `stale`: the
         *     callee now holds more than the grant recorded (`drift` lists what). Approving
         *     re-approves it against what the callee holds now: the old grant is kept as
         *     `superseded` and the answer is the new, approved grant. Under the governed
         *     profile a stale grant is re-approved through a new change request, and this
         *     answers 409 `DELEGATION_GOVERNED` with that request. NOTE(W2):
         *     internal/api/v2/delegationgrants/handler.go:270 (`Approve`).
         */
        post: operations["approveDelegationGrant"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/elitea_core/delegation_grants/prompt_lib/{project_id}/{application_id}": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description The caller agent or pipeline Y of the edges, the one whose editors approve. */
                application_id: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        /**
         * The delegation grants of an agent's composition edges
         * @description Client contract 1.58, ADR-0044 amendment 1. Attaching a sub-agent, an agent
         *     used as a tool or a pipeline child X to this agent Y creates one grant for the
         *     edge Y to X. It lists what X held when it was attached (its toolkits, the tools
         *     selected on each, its credential references, declared data classes and the
         *     egress hosts its toolkits reach), pinned to the digest of that set. This lists
         *     the edges' active grants (`pending`, `approved` or `stale`); `history=true` adds
         *     the `superseded` and `revoked` ones. A grant is `stale` when its callee
         *     changed after approval: the grant keeps covering the set it recorded and what
         *     was added is left out of the callee's run. Needs the permission that reads an
         *     agent. NOTE(W2): internal/api/v2/delegationgrants/handler.go:177 (`List`).
         */
        get: operations["listDelegationGrants"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/elitea_core/delegation_preview/prompt_lib/{project_id}/{application_id}": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description The caller agent or pipeline Y of the edge. */
                application_id: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        /**
         * What an attached agent will be able to use
         * @description Client contract 1.58, ADR-0044 amendment 1. For the attach dialog: what the
         *     callee version holds (`items`), the part the person asking could approve
         *     because they hold access to it (`approvable`), the part that would stay out of
         *     the grant because they do not (`withheld`), the closure (the callee and the
         *     callees it reaches through APPROVED grants, with what each holds) as
         *     information, and the edge's active grant when it has one. The closure is not
         *     approved by approving this edge: every hop needs its own grant, approved by an
         *     editor of the agent that makes the call. Needs the permission that reads an
         *     agent. NOTE(W2): internal/api/v2/delegationgrants/handler.go:358 (`Preview`).
         */
        get: operations["previewDelegationGrant"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/elitea_core/generate_application_draft_stream/prompt_lib/{project_id}": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        get?: never;
        put?: never;
        /**
         * Draft an agent conversationally, streamed as Server-Sent Events
         * @description Client contract 1.28 (ADR-0037 decision 4). The streaming twin of
         *     generateApplicationDraft: one gateway completion per call, through
         *     the same gRPC-over-mTLS hop (`GatewayService.ChatCompletions`,
         *     server-streaming), billed to the caller against the project budget
         *     like `predict_llm`. Nothing is saved: the client reviews the draft
         *     and saves it through createApplication.
         *
         *     `conversation_history` carries the builder conversation so far and
         *     `current_draft` the draft being improved, so a person can refine a
         *     draft over several turns. Gated on
         *     `models.applications.applications.create`, as the one-shot route.
         *
         *     FAILURES BEFORE THE STREAM OPENS answer a plain JSON status: 400 an
         *     unusable body, 503 no LLM gateway configured. The stream then opens
         *     at once, before the gateway answers, so the keepalive can hold the
         *     connection while a reasoning model thinks. From then on the status
         *     is 200 and a failure is the last frame, `draft.error`, whose
         *     `status` is what the one-shot route answers for the same failure
         *     (502 the gateway hop failed, 422 an unusable draft).
         *
         *     FRAMES (`event:`, each `data` one JSON object):
         *     `draft.token` (DraftStreamToken: a model text delta, for display
         *     only — it is the raw JSON the model writes), `draft.complete`
         *     (ApplicationDraft: the full draft, truncated to the caps and
         *     validated against AgentDefinition exactly as the one-shot route
         *     does, then the stream ends), `draft.error` (DraftStreamError, then
         *     the stream ends). Comment lines (`: keepalive`) keep an idle
         *     connection open while the model thinks. A client must ignore an
         *     unknown event type.
         */
        post: operations["generateApplicationDraftStream"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/elitea_core/guardrail_notices/prompt_lib/{project_id}/{run_id}": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
                /** @description The run (execution) id. */
                run_id: components["parameters"]["RunStepRunId"];
            };
            cookie?: never;
        };
        /**
         * What the content guardrails did to a run, for the chat
         * @description The guardrail verdicts of a run that the person must be told about, merged to one notice per guardrail, stage and kind (ADR-0043 decision 1): a request or an answer the gateway blocked, content it redacted (masked), content a `warn` guardrail warned about, and a guardrail with fail mode closed that could not run. A notice names the stage, the action, the guardrail (the governance entry's name) and the finding labels such as `email`. It never holds the inspected text or the matched value. A run with no notice, and an unknown run, answer an empty list. The gateway writes verdicts up to one second after the request, so a client asks again once when a turn failed or ended and the list is empty. Requires `models.chat.messages.create`, the permission that sends a chat message; reading the full verdicts needs `runs.evidence.read` (listRunSteps).
         */
        get: operations["listRunGuardrailNotices"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/elitea_core/marketplace_feedback/prompt_lib/{project_id}/{listing_id}": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                listing_id: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        /**
         * The Feedback section of a listing
         * @description A page of reviews and workforce reports, newest first, the rating
         *     distribution of each version and the signals beside it. `version_id`
         *     filters the items to one version and `kind` to one kind. A hidden item
         *     is shown only to a platform administrator and to its author. No item
         *     carries a project id or a project name: a review names its author, and
         *     a workforce report reads "Workforce report from a hiring project"
         *     (internal/api/v2/eliteacore/marketplace_feedback.go).
         */
        get: operations["getMarketplaceFeedback"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/elitea_core/marketplace_listings/prompt_lib/{project_id}": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        /**
         * Search the Marketplace
         * @description Facet search over the listings (ADR-0051 decision 2). Answers
         *     `{rows, total, facets}`. `project_id` is the project that hires: the
         *     `hired_here` filter and the `hired` field read it.
         *
         *     Every parameter is validated in internal/marketplace/search.go. A
         *     `kind`, `sort`, `max_tier` or numeric parameter outside its range
         *     answers 400. `query` matches the name, description and soul summary;
         *     the pattern is a bind parameter. The `facets` counts ignore the facet
         *     they describe.
         */
        get: operations["searchMarketplaceListings"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/elitea_core/memories/prompt_lib/{project_id}": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        /**
         * List the caller's own persistent, cross-conversation memories
         * @description internal/api/v2/memories/handler.go's List (#870). Answers only the
         *     AUTHENTICATED caller's own entries in this project — never another
         *     user's, and never gated by an "admin sees everyone's memories" mode.
         *     Most recent first. `q`, when given, filters by a case-insensitive
         *     substring match over content and tags.
         */
        get: operations["listMemories"];
        put?: never;
        /**
         * Save a new persistent, cross-conversation memory
         * @description internal/api/v2/memories/handler.go's Create (#870). Used both by
         *     Settings > Memory's "Add memory" control and by the chat message
         *     "Remember this" action (which additionally sends
         *     `source_conversation_id`). Client contract 1.20: the desktop's
         *     `save_memory` tool (#1233) writes through it.
         */
        post: operations["createMemory"];
        /**
         * Delete every one of the caller's own memories in this project
         * @description internal/api/v2/memories/handler.go's ClearAll (#870). Settings >
         *     Memory's "Clear all" control, after its own confirmation dialog.
         *     Never touches another user's memories.
         */
        delete: operations["clearMemories"];
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/elitea_core/memory/prompt_lib/{project_id}/{memory_id}": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                memory_id: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        get?: never;
        put?: never;
        post?: never;
        /**
         * Delete one of the caller's own memories
         * @description internal/api/v2/memories/handler.go's Delete (#870). Idempotent: a
         *     `memory_id` that never existed, or already belonged to someone else,
         *     answers 204 the same as a successful delete — the same
         *     DeleteMessageFeedback-style shape, matching MemoriesRepo.Delete's own
         *     comment.
         */
        delete: operations["deleteMemory"];
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/elitea_core/message_feedback/prompt_lib/{project_id}/{message_id}": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description The message-GROUP uuid — the same `{messageID}` GetMessage and DeleteMessage share (internal/api/v2/conversations/handler.go). */
                message_id: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        /**
         * Aggregate like/dislike counts for one message, plus the caller's own vote
         * @description internal/api/v2/conversations/handler.go's GetMessageFeedback (#880).
         *     Reads p_{project_id}.chat_message_feedback
         *     (tenant/0135_chat_message_feedback.sql). `mine` is absent when the
         *     caller has not rated this message.
         */
        get: operations["getMessageFeedback"];
        put?: never;
        /**
         * Like or dislike a message, with an optional comment
         * @description internal/api/v2/conversations/handler.go's SetMessageFeedback (#880).
         *     Upserts into p_{project_id}.chat_message_feedback — a second call
         *     from the same user REPLACES their rating and comment rather than
         *     adding a second row (UNIQUE(message_group_uuid, user_id)). Returns
         *     the updated aggregate, same shape as the GET.
         */
        post: operations["setMessageFeedback"];
        /**
         * Retract the caller's own like/dislike on a message
         * @description internal/api/v2/conversations/handler.go's DeleteMessageFeedback
         *     (#880). Removes only the CALLER's own row; other users' feedback on
         *     the same message is untouched. Returns the updated aggregate.
         */
        delete: operations["deleteMessageFeedback"];
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/elitea_core/message_trace/prompt_lib/{project_id}/{step_id}": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
                step_id: string;
            };
            cookie?: never;
        };
        /**
         * One trace step in full, fetched on pin expand
         * @description The light projection plus the heavy fields.
         *
         *     `message_group_id` is REQUIRED and is matched together with the step
         *     id: it is what confines a step id to the message the caller is
         *     reading, so a step from elsewhere is a 404 rather than a body.
         */
        get: operations["getMessageTrace"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/elitea_core/message_traces/prompt_lib/{project_id}/{conversation_id}": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                conversation_id: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        /**
         * Trace steps for a conversation — the pin strip under each answer
         * @description The LIGHT projection: labels, ordering and the bounded `attrs` display
         *     sidecar. The heavy fields (tool_inputs, tool_output, text, thinking)
         *     are detail-only and are fetched one step at a time through
         *     getMessageTrace, so rendering a conversation's chips never detoasts
         *     them.
         *
         *     Rows are ordered by (started_at, id) with null timestamps last. Blank
         *     thinking steps — transition markers the runtime emits with an action
         *     but no text — are excluded, because the client draws a pin for every
         *     row it receives.
         *
         *     `total` is null unless include_total=true, so "not counted" stays
         *     distinguishable from "counted zero".
         */
        get: operations["listMessageTraces"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/elitea_core/messages/prompt_lib/{project_id}/{conversation_id}": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description The conversation. On a send it must equal the body's `conversation_uuid`. */
                conversation_id: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        /**
         * A conversation's transcript, paged or as a delta
         * @description Legacy mode pages message groups newest first (`limit`, default 10,
         *     at most 100; `offset`). With `changes_since` (ADR-0025 WP6) it answers
         *     the groups changed since the cursor, oldest change first, the
         *     tombstones of deleted groups and the next cursor; `offset`, `page`,
         *     `sort_by`, `sort_order` and `query` are then ignored. A group that is
         *     still streaming changes again when it settles, so a delta returns it
         *     again; upsert by `id`.
         */
        get: operations["listConversationMessages"];
        put?: never;
        /**
         * Send a chat message and start the answering turn
         * @description Admits one turn and answers at once with the turn's `events_url`; the
         *     answer streams on that URL (streamExecutionEvents) and is stored in
         *     the transcript as it settles.
         *
         *     IDEMPOTENCY. `question_id` is required, client generated and a
         *     LOWERCASE canonical UUID. It is the admission idempotency key:
         *     - the same `question_id` with the same body replays the original
         *       admission — 200 with `created: false` and the SAME `execution_id`,
         *       `response_message_id` and `events_url`;
         *     - the same `question_id` with a different body answers 409
         *       (`Agent execution request conflicts with an existing turn`).
         *     So a client that lost the response (timeout, dropped connection)
         *     resends the identical request and follows the `events_url` it gets
         *     back; it never mints a new `question_id` for a retry.
         *
         *     `execution_contract` selects the turn kind:
         *     `agent.execute.application.v1` (an agent or pipeline participant,
         *     `participant_id` > 0) or `agent.execute.adhoc.v1` (a model chat,
         *     `llm_settings` required). A body the current execution path cannot
         *     run answers 422 `unsupported_agent_execution`. While the previous
         *     answer of this conversation is still settling, the server waits up to
         *     about 3 s before it decides.
         *
         *     PEOPLE-ONLY MESSAGES (client contract 1.53). A message that mentions
         *     people (`user_ids`, or `is_mentioning_everyone`) and names no agent
         *     in `addressed_to` is a message to those people. It is stored in the
         *     conversation as the sender's message and notifies the people it
         *     names, and it starts NO turn: not the conversation's model, not the
         *     agent the history last addressed, and not a lead agent. The answer
         *     is 201 with `turn_started` false and no `events_url`; there is
         *     nothing to stream. The decision is the server's and is made before
         *     `participant_id`, `llm_settings` and `execution_contract` are read
         *     (`participant_id` is what a client sends for any unaddressed message,
         *     so it does not say that an agent was addressed); the `execution_contract`
         *     query value only has to be one of the two. A message that addresses
         *     an agent (`addressed_to`) still goes to that agent whether or not it
         *     also mentions people, and its people are notified. A message with no
         *     mention is unchanged. `question_id` is the idempotency key here too:
         *     a replay answers 201 with `created` false and notifies nobody again.
         */
        post: operations["sendChatMessage"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/elitea_core/participant_candidates/prompt_lib/{project_id}/{conversation_id}": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description The conversation's id. */
                conversation_id: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        /**
         * The people who may be added to a conversation
         * @description Members of the project (platform system accounts and suspended users
         *     excluded), filtered by `q` and paged by `cursor`. Needs
         *     `models.chat.participants.create` — the permission of the add this
         *     list feeds — and access to the conversation. `already_participant`
         *     marks members who are participants of THIS conversation already
         *     (the caller is usually one). Ordered by display name, then user id;
         *     the order is stable, so a cursor never repeats or skips a member.
         *     Add a candidate with `addConversationParticipants` and
         *     `{entity_name: user, entity_meta: {id: user_id, user_name: name}}`.
         *     NOTE(W2): internal/api/v2/conversations/candidates.go:83
         *     (`ListParticipantCandidates`).
         */
        get: operations["listParticipantCandidates"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/elitea_core/participant/prompt_lib/{project_id}/{conversation_id}/{participant_id}": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description The conversation's id. */
                conversation_id: string;
                /** @description The participant row id (`ConversationParticipant.id`), not the entity id. */
                participant_id: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        get?: never;
        put?: never;
        post?: never;
        /**
         * Remove a participant from a conversation
         * @description Needs `models.chat.participant.delete` and access to the
         *     conversation. The conversation's author cannot be removed (400). An
         *     id that is not a participant of this conversation is 404.
         *     NOTE(W2): internal/api/v2/conversations/handler.go:1399
         *     (`RemoveParticipant`).
         */
        delete: operations["deleteConversationParticipant"];
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/elitea_core/participants/prompt_lib/{project_id}/{conversation_id}": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description The conversation's id. */
                conversation_id: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        get?: never;
        put?: never;
        /**
         * Add participants (people, agents, pipelines, toolkits, models) to a conversation
         * @description Needs `models.chat.participants.create` and access to the
         *     conversation. The body is ONE participant object or an array of at
         *     most 100. The batch is all-or-nothing.
         *
         *     Per kind (`entity_name`):
         *     - `user`: `entity_meta.id` is the USER id. Send
         *       `entity_meta.user_name` too; it becomes the participant's
         *       `meta.user_name`, which is what transcripts show.
         *     - `application` and `pipeline`: `entity_meta.id` and
         *       `entity_meta.project_id` (defaults to the path project), plus
         *       `entity_meta.name` for display. Send `entity_settings.version_id`:
         *       a chat send to an application participant runs that version, and a
         *       participant without one cannot be targeted by a send.
         *     - `toolkit`: `entity_meta.id` and `entity_meta.project_id`, as above.
         *       A conversation may hold a toolkit AND an agent (since #3591): each
         *       turn of the agent then gets the conversation's toolkits on top of
         *       the tools of its version, a toolkit the version already holds only
         *       once. A toolkit that is deleted, of another project, or not a
         *       toolkit refuses the send with 422 `toolkit_invalid`; that is the
         *       only refusal for the pair.
         *     - `llm`: `entity_meta.model_name`.
         *     - `dummy`: no keys.
         *
         *     The answer is the participant rows of THIS request, in request
         *     order. An entity that is already a participant is not added twice:
         *     its existing row (and id) is answered again, so a retried add is
         *     safe. NOTE(W2): internal/api/v2/conversations/handler.go:1297
         *     (`AddParticipant`).
         */
        post: operations["addConversationParticipants"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/elitea_core/public_application/prompt_lib/{application_id}/{version_name}": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                application_id: string;
                version_name: string;
            };
            cookie?: never;
        };
        /**
         * Retrieve a published application by public name and version label
         * @description NOTE(W2): internal/api/v2/eliteacore/handler.go:1319-1483.
         */
        get: operations["getPublicApplication"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/elitea_core/public_applications/prompt_lib": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        /**
         * List published applications visible without project membership
         * @description The public catalogue. Answers `{rows, total}` where `total` counts the
         *     FILTERED set, not the whole catalogue, so a client can page through it.
         *
         *     Every parameter below is read by
         *     internal/api/v2/eliteacore/public_applications.go. A `sort_by`,
         *     `sort_order`, `agents_type` or `statuses` value outside its allowlist,
         *     or a `limit`/`offset` outside its range, is refused with 400 and a body
         *     naming the parameter (InvalidQueryParameterError) — it is never
         *     silently ignored. A native client whose `X-Client-Version` does not
         *     parse gets the same status and the same `{error, error_description}`
         *     keys, with `error: invalid_client_version`.
         *
         *     Trending (`trend_start_period`/`trend_end_period`) is the one
         *     legacy-runtime parameter still missing here.
         */
        get: operations["listPublicApplications"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/elitea_core/recommendations/prompt_lib/{project_id}": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        /**
         * Get recommended applications for a project
         * @description NOTE(W2): internal/api/v2/eliteacore/handler.go:1705-1734 —
         *     {applications, total} envelope (NOT a bare array); limit/days are
         *     accepted but not read (hard LIMIT 10).
         */
        get: operations["getRecommendations"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/elitea_core/regenerate/prompt_lib/{project_id}/{message_id}": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description The assistant answer to regenerate (its `id`, the send's `response_message_id`). */
                message_id: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        get?: never;
        put?: never;
        /**
         * Regenerate an answer, optionally from an edited question
         * @description Starts a turn that rewrites the answer in place and answers like the
         *     send. `regeneration_id` (client generated, lowercase canonical UUID)
         *     is the idempotency key: the same id replays the admission, so a retry
         *     reuses it. While the previous answer is still being finalised the
         *     route answers 409 `agent_regeneration_pending` with `Retry-After: 1`
         *     and `retryable: true`.
         */
        post: operations["regenerateChatMessage"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/elitea_core/security_signals/prompt_lib/{project_id}/{signal_id}": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
                /** @description The signal's event id (the `event_id` of its `elitea.audit.v1` envelope). Never a blocked-notice reference. An id the caller's partition does not hold answers 404. */
                signal_id: components["parameters"]["SecuritySignalId"];
            };
            cookie?: never;
        };
        /**
         * Read one security signal of a project
         * @description The project security view's detail and the mobile signal screen (ADR-0058 stories E5.2a and E5.16). A signal of another project, or of the platform partition, answers 404. Requires `security.signals.project.view` in the project.
         */
        get: operations["getProjectSecuritySignal"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/elitea_core/skills/prompt_lib/{project_id}": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        /**
         * Paginated list of skills for a project
         * @description NOTE(W2): internal/api/v2/skills/handler.go:61-78 — {items, total,
         *     page, page_size, total_pages}; pagination via ?page/?page_size
         *     (limit/offset accepted but not read).
         */
        get: operations["listSkills"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/elitea_core/task/prompt_lib/{project_id}/{response_message_id}": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
                /** @description The running answer to stop (its `id`, the send's or the regeneration's `response_message_id`). */
                response_message_id: string;
            };
            cookie?: never;
        };
        get?: never;
        put?: never;
        post?: never;
        /**
         * Stop a running answer on the server
         * @description Client contract 1.3. Stops the turn that is writing this answer: the
         *     execution's desired state becomes CANCELLED, which both workers
         *     observe (the Python worker on its next lease poll or output
         *     acknowledgement, after any synchronous SDK step already running; the
         *     Rust worker through its lease monitor, which stops the model run) and
         *     settle as cancelled. Dropping the stream alone does
         *     NOT stop the run; it keeps spending the budget.
         *
         *     What happens to the answer: a turn stopped before any output is
         *     removed together with its question; a regeneration stopped before
         *     any output keeps its question and its answer, settled empty (the
         *     previous text is not restored); a turn with partial output keeps
         *     what was written. After a 204, close the stream and reload the
         *     transcript rather than waiting for a terminal frame.
         *
         *     Only the conversation's author, or the user who asked the question,
         *     may stop it (internal/api/v2/agentexecution/cancel.go). The project
         *     permission check runs before the route reads anything, so an
         *     invalid project id answers 403, like a project the caller cannot
         *     use.
         *
         *     Idempotent for the same caller: stopping an answer that this caller
         *     already stopped answers 204 again, also after the run has settled.
         *     The response message id may be sent in either case; the server folds
         *     it to the lowercase spelling it stored.
         *     An answer that completed (or failed) on its own, one that is not this
         *     caller's, or one that does not exist answers 409 without saying
         *     which; for a completed answer the transcript already holds it.
         */
        delete: operations["cancelChatExecution"];
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/elitea_core/task/prompt_lib/{project_id}/{response_message_id}/steering": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
                /** @description The running answer to steer (its `id`, the send's or the regeneration's `response_message_id`). */
                response_message_id: string;
            };
            cookie?: never;
        };
        /**
         * List the steering messages of an answer
         * @description Client contract 1.27. Every steering message of this answer's turn,
         *     oldest first, in every state (see steerChatExecution). A client that
         *     reloads uses it to show the pending and injected messages, and to
         *     find `turn_ended` messages that still wait to be sent. The same
         *     participant rule and permission as the queue apply; a conversation
         *     the caller is not in answers an empty list.
         */
        get: operations["listChatExecutionSteering"];
        put?: never;
        /**
         * Queue a steering message for a running answer
         * @description Client contract 1.27. Queues a user message against the turn that
         *     writes this answer. The turn does not stop. The worker injects the
         *     message at its next safe point: after the current tool calls finish
         *     and before the next model request. The model reads it as a new user
         *     message in the same turn. It is not a new turn.
         *
         *     STATES. A message is `pending` until the worker injects it, then
         *     `injected`. An injected message is a normal user message of the
         *     conversation (`message_id`), placed directly after the turn's
         *     question, so a reload and every other client see it. A pending
         *     message that the author removes is `removed`. A pending message that
         *     no safe point reached before the turn ended is `turn_ended`, and
         *     becomes the next turn's message through ONE hand-off, so nothing is
         *     lost and no turn starts twice: the client calls
         *     handOffChatExecutionSteering, which takes the caller's `turn_ended`
         *     messages atomically (`handed_off`), and then sends their texts as
         *     one message. When no client hands them off within about 10 seconds
         *     of the turn's end, the server takes them the same way and starts the
         *     next turn itself, as the author, with the previous turn's
         *     participant and its stored settings, after it checks the author's
         *     permission again (`handed_off`; a reload or a list shows it). That
         *     turn has no MCP tokens of the client: an MCP server that needs one
         *     asks for authorization, as for a client that holds no token.
         *     Whoever takes the messages first wins; the other gets an empty list.
         *     A turn that the user STOPPED, or that FAILED, is never continued by
         *     the server: its `turn_ended` messages wait for the author, and the
         *     client offers to send them as the next message (it does not send
         *     them by itself).
         *     When the author already sent a newer message in the conversation
         *     after the turn ended, the server CARRIES the messages over to the
         *     author's newer turn: they move to the newer answer (same `id`,
         *     `response_message_id` of the newer answer, `revision` + 1) and
         *     `steer.queued` goes on the newer turn's stream. A running newer turn
         *     injects them at its next safe point, before its own steering
         *     messages. A newer turn that ended, or a pipeline turn, leaves them
         *     `turn_ended` on the newer answer, and that answer's hand-off starts
         *     the next turn with them. Nothing is dropped.
         *
         *     EVENTS. The execution event stream
         *     (`/api/v2/executions/{project_id}/{execution_id}/events`) carries
         *     `steer.queued` (a new or edited pending message), `steer.injected`
         *     (with `message_id`) and `steer.dropped` (`reason: removed`). The
         *     `data` of each is one SteeringMessage, plus `reason` on
         *     `steer.dropped`.
         *
         *     WHO. The permission is the send's (`models.chat.messages.create`),
         *     and the caller must be a user participant of the conversation. A
         *     pipeline turn has no safe point and answers 409
         *     `steering_not_supported`; a turn that is not running answers 409
         *     `turn_not_running` (send a new message instead).
         *
         *     BOUNDS. `content` is at most 16 KiB of UTF-8. At most 10 messages
         *     wait per turn (409 `steering_queue_full`). At most 30 queued
         *     messages a minute per caller on each server replica (429
         *     `rate_limited` with Retry-After). Every queue, edit and removal is
         *     audited with a SHA-256 of the content, never the content.
         *
         *     IDEMPOTENCY. `Idempotency-Key` is REQUIRED (400
         *     `idempotency_key_required`): a retry with the same key and content
         *     answers the first call's message again. The same key with a different
         *     content is 409 `idempotency_conflict`.
         */
        post: operations["steerChatExecution"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/elitea_core/task/prompt_lib/{project_id}/{response_message_id}/steering/{steering_id}": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
                /** @description The answer the steering message was queued against. */
                response_message_id: string;
                /** @description The steering message (its `id`). */
                steering_id: string;
            };
            cookie?: never;
        };
        get?: never;
        put?: never;
        post?: never;
        /**
         * Remove a steering message before it is injected
         * @description Client contract 1.27. Removes a PENDING or `turn_ended` message (it
         *     becomes `removed`); for a pending one the stream carries
         *     `steer.dropped` with `reason: removed`. Only the author may remove
         *     it. Idempotent: removing a removed message answers 204 again. An
         *     injected message is part of the conversation and answers 409
         *     `steering_not_pending`.
         */
        delete: operations["removeChatExecutionSteering"];
        options?: never;
        head?: never;
        /**
         * Edit a pending steering message
         * @description Client contract 1.27. Replaces the content of a PENDING message
         *     and advances `revision`; the stream carries `steer.queued` again.
         *     Only the message's author may edit it. A message that the worker
         *     already injected, or that is removed or `turn_ended`, answers 409
         *     `steering_not_pending`: the edit lost the race with the safe point.
         *     The same bounds and audit as the queue apply.
         */
        patch: operations["updateChatExecutionSteering"];
        trace?: never;
    };
    "/elitea_core/task/prompt_lib/{project_id}/{response_message_id}/steering/handoff": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
                /** @description The ended answer whose `turn_ended` messages are taken. */
                response_message_id: string;
            };
            cookie?: never;
        };
        get?: never;
        put?: never;
        /**
         * Take the caller's turn_ended steering messages as the next message
         * @description Client contract 1.27. Takes, in one transaction, every `turn_ended`
         *     steering message of this answer that the CALLER queued, marks them
         *     `handed_off` and answers them, oldest first. The client then sends
         *     their texts, joined with a blank line, as one normal message (the
         *     same send as the composer). The server's own hand-off (about 10
         *     seconds after the turn ends, see steerChatExecution) takes rows the
         *     same way, so a message is taken once: when the server took them
         *     first, the list is empty and the client sends nothing.
         *
         *     IDEMPOTENCY. `Idempotency-Key` is REQUIRED (400
         *     `idempotency_key_required`): a retry with the same key answers the
         *     same messages again, so a lost answer loses no text. A running turn
         *     answers an empty list (its messages are not `turn_ended`).
         *
         *     NO LOST TEXT. The body names the `question_id` that the client's
         *     next send uses. When no message with that id exists about a minute
         *     after the hand-off (the tab closed before it sent), the server
         *     starts that turn itself with the same question id and the same
         *     text, as its own hand-off does. A late send of the client then
         *     reaches the same turn, because the start is idempotent by question
         *     id.
         */
        post: operations["handOffChatExecutionSteering"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/elitea_core/tool/prompt_lib/{project_id}/{tool_id}": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
                tool_id: string;
            };
            cookie?: never;
        };
        /**
         * Retrieve a single toolkit instance
         * @description NOTE(1c): internal/api/v2/toolkits/handler.go:586-595 (Get) calling
         *     pgRepo.GetToolkit. Registered at internal/api/router.go:648/673.
         *
         *     This route has always been mounted; it was simply absent from this
         *     spec, which is why `apps/elitea-web`'s features/toolkits/api/toolkits.ts
         *     calls it handwritten via `eliteaFetch` instead of a generated hook.
         *     404 means the toolkit is not in this project: no row, an id that is
         *     not a number, or a project id that cannot name a project. Any other
         *     read failure answers 500, so a client that leaves the editor on a 404
         *     (the web toolkit editor, issue 3390) does not leave for a toolkit
         *     that exists.
         */
        get: operations["getToolkit"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/elitea_core/toolkit_available_tools/prompt_lib/{project_id}/{toolkit_id}": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
                /** @description Saved toolkit ID in the authorized project. */
                toolkit_id: string;
            };
            cookie?: never;
        };
        /**
         * Discover tools and argument schemas from one saved toolkit
         * @description Main reads the saved toolkit with the authenticated actor's access.
         *     Main freezes configuration references and operator guardrails before admission.
         *     The worker discovers tools from those immutable inputs.
         *     The response contains the accepted immutable result artifact.
         *     Discovery is unavailable until the runtime activation flag is enabled.
         */
        get: operations["listToolkitAvailableTools"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/elitea_core/tools/prompt_lib/{project_id}": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        /**
         * List toolkit (tool) instances for a project
         * @description NOTE(W2): internal/api/v2/toolkits/handler.go:512-535 (List) calling
         *     pgRepo.ListToolkits (:811-860). limit/offset are read from the query
         *     string with their OWN clamp — out-of-[1,100] resets to 20
         *     (handler.go:518-520), narrower than the shared Limit parameter's
         *     documented [1,1000]/default 20; offset<0 resets to 0 (:521-523).
         *     The caller must be a member of {project_id} (or a super-admin), and a
         *     repository failure is returned as a safe 500 error.
         *
         *     `mcp` and `query` filter on the server
         *     (internal/api/v2/toolkits/handler.go, parseInstanceListFilter and
         *     instanceWhere), so a picker can page MCP servers and plain toolkits
         *     separately. `total` is the filtered total. Rows are ordered by name,
         *     then id, so offset paging reaches every row once. A bad `mcp` or an
         *     over-long `query` returns 400 `{"error": ...}`. That body has no
         *     `error_description`, so it is not the InvalidClientVersionError the 400
         *     entry below names: the client-contract lock allows no change to that
         *     entry within this major.
         *
         *     When `mcp` is present (true or false) the list is the typed listing:
         *     it also leaves out the `application` rows (agent-as-tool links), as the
         *     legacy toolkits_listing does. When `mcp` is absent the raw listing is
         *     unchanged and still holds them.
         */
        get: operations["listToolkitInstances"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/elitea_core/usage/prompt_lib/{project_id}/usage": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        /**
         * Current-period usage against the applicable budget
         * @description Backs Settings → Usage. The period is the current calendar month and is
         *     reported back in `period_start`, `period_end` and `resets_at`, so no
         *     date range is accepted.
         *
         *     `scope=project` reports the whole project; `scope=user` reports only the
         *     calling member's own budget within it.
         *
         *     The dimensional views — `daily`, `models` and the token totals — come
         *     from the per-request usage ledger added by issue #320. They are ABSENT,
         *     not empty, when the ledger holds no row for the scope in this period:
         *     an empty series reads as "no calls were made", which is a different and
         *     wrong claim about a deployment upgraded part-way through a period.
         *     `usage_events_available` says which case the payload is in, exactly as
         *     `spend_available` distinguishes "no spend yet" from "no data".
         *
         *     A member who may not see platform cost figures receives the same payload
         *     with `monthly_limit`, `effective_limit`, `spend`, `remaining` and
         *     `currency` REMOVED and `can_see_amounts: false`; the `spend` inside each
         *     `daily` and `models` row is removed too, because leaving the same money
         *     in a per-day series would make the control decorative. Percentages, the
         *     warning threshold, the period and the token counts are still present, so
         *     the usage bar and the charts still render. Project admins, and the owner
         *     of a personal project, see the amounts.
         */
        get: operations["getProjectUsage"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/elitea_core/workspace_handoff_pull_request_credential/prompt_lib/{project_id}/{conversation_uuid}": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description The Local work thread's conversation UUID, lowercase canonical. */
                conversation_uuid: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        get?: never;
        /**
         * Choose the GitHub or GitLab configuration a cloud thread pushes and opens pull requests through
         * @description Client contract 1.29 (ADR-0034 decision 10, amended 2026-10-26). The
         *     cloud executor's `git_push` and `open_pull_request` (a merge request
         *     on GitLab) write through this configuration: Main expands it as the
         *     owner only for a running cloud turn of the thread, over the
         *     claim-bound runtime plane, and the token never reaches the sandbox;
         *     the worker sends it only to the configuration's own host over HTTPS.
         *     The worker refuses a configuration whose host or repository is not
         *     the folder's upstream remote's. The thread's
         *     owner only, cookie or token, while the thread has a cloud copy; a
         *     choice (not `null`) only while the policy allows pull requests.
         */
        put: operations["setWorkspaceHandoffPullRequestCredential"];
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/elitea_core/workspace_handoff_reclaim_request/prompt_lib/{project_id}/{conversation_uuid}": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description The Local work thread's conversation UUID, lowercase canonical. */
                conversation_uuid: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        get?: never;
        put?: never;
        /**
         * Ask the owner's desktop to take a thread back
         * @description Client contract 1.8 (ADR-0034 decision 7). The web or mobile Take
         *     back: it sends the owner a notification (`workspace_reclaim_requested`)
         *     and changes no state. The owner only, cookie or token.
         */
        post: operations["requestWorkspaceHandoffReclaim"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/elitea_core/workspace_handoff/prompt_lib/{project_id}/{conversation_uuid}": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description The Local work thread's conversation UUID, lowercase canonical. */
                conversation_uuid: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        /**
         * Read a thread's handoff state
         * @description Client contract 1.8 (ADR-0034 decision 14). The banner state. A thread
         *     with no handoff answers `{"state": "LOCAL", "epoch": 0}`. Any caller who
         *     may read the conversation (cookie or token, with
         *     `models.chat.conversation.details`).
         */
        get: operations["getWorkspaceHandoff"];
        put?: never;
        post?: never;
        /**
         * Erase a thread's cloud copy
         * @description Client contract 1.8 (ADR-0034 decision 12). Ends the handoff in any
         *     state (a send in HANDING_OFF is cancelled), cancels a running cloud
         *     turn, sets the state to LOCAL and erases the cloud copy's objects. The
         *     owner, or a caller with `models.project_settings.edit`. Idempotent.
         */
        delete: operations["eraseWorkspaceHandoff"];
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/notifications/notification/prompt_lib/{project_id}/{notification_id}": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                notification_id: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        get?: never;
        /**
         * Mark one of the caller's notifications seen
         * @description Takes no body and answers the notification. An id that is not the
         *     caller's answers 400 "Notification is not found" (not 404).
         */
        put: operations["markNotificationSeen"];
        post?: never;
        /**
         * Delete one of the caller's notifications
         * @description Deletes one notification of the CALLER. The deletion reaches the caller's other devices as a `deleted` tombstone in the `changes_since` delta of listNotifications (shared migration 0144).
         */
        delete: operations["deleteNotification"];
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/notifications/notifications/prompt_lib/{project_id}": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        /**
         * The caller's notifications, paged or as a delta
         * @description The caller's own notifications (the project in the path is the
         *     permission scope). Legacy mode pages them (`limit` 1..1000, default
         *     10; `offset`; `only_new`; `search`; `event_type`; `sort_by`,
         *     `sort_order`; `only_total=true` answers `total` alone). With
         *     `changes_since` (ADR-0025 WP6) it answers the notifications changed
         *     since the cursor, oldest change first, plus tombstones; combining it
         *     with `offset`, `only_new`, `only_total`, `search`, `event_type`,
         *     `sort_by` or `sort_order` is a 400 `invalid_sync_request`.
         */
        get: operations["listNotifications"];
        /** Mark several (or all) of the caller's notifications seen or unseen */
        put: operations["markNotificationsSeen"];
        post?: never;
        /**
         * Delete several of the caller's notifications
         * @description Deletes the listed notifications of the CALLER; an id that is not the caller's is skipped, and `deleted` counts what was removed. Each deletion reaches the caller's other devices as a `deleted` tombstone in the `changes_since` delta of listNotifications (shared migration 0144's AFTER DELETE trigger), so a dismissed item does not come back on another device.
         */
        delete: operations["deleteNotifications"];
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/projects/{project_id}/agent_monitoring/notice": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        /**
         * Whether the chat must say that answers may be scored
         * @description One boolean for the chat screen (ADR-0040 Amendment 1): true while the project's consent to score agents from chat history is in force, so the chat shows a one-line notice. The answer says nothing about agents, runs or the person who decided. Requires `models.chat.conversations.list`, the permission to read chats of the project, so a viewer is told too. When the consent cannot be read, the answer is an error, never `false`.
         */
        get: operations["getMonitoringNotice"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/projects/project/default": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        /**
         * List projects accessible to the caller
         * @description NOTE(W2): PLAIN ARRAY of ProjectWithGroups. The route is
         *     internal/api/v2/projects/handler.go:157 (GetCurrentProjectList), which
         *     calls getCurrentProjects at :161. The Project struct is at :134-143.
         *     assembleProjects at :227-252 collapses the joined rows into one item
         *     per project.
         *
         *     The handler reads `check_public_role` as presence only. Any value, also
         *     `false`, sets the flag true. The flag reaches the query, which then
         *     hides the project `public_project_id` from a caller who is not an admin
         *     of it. The list needs `public_project_id` for nothing else.
         */
        get: operations["listProjects"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/security_signals/{signal_id}": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description The signal's event id (the `event_id` of its `elitea.audit.v1` envelope). Never a blocked-notice reference. An id the caller's partition does not hold answers 404. */
                signal_id: components["parameters"]["SecuritySignalId"];
            };
            cookie?: never;
        };
        /**
         * Read one security signal of any project (the address native apps use)
         * @description The same read as `getSecuritySignal`, at an address that names neither the console nor a mode: the mobile signal screen (ADR-0058 story E5.16). The same permission and the same answer. The envelope's signal object as stored, the actor and its role, the provenance, the contributing signals of a derived signal, and the run and conversation ids of the evidence link. Gated on `security.signals.view` in the administration mode.
         */
        get: operations["getClientSecuritySignal"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/social/author": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        /**
         * Get the authenticated user's own social/author profile
         * @description NOTE(W2): internal/api/v2/social/handler.go:51-123 (GetAuthor). Reads
         *     centry.social_users joined to auth_core__user; on no matching row or
         *     any query error, falls back to a defaulted response built from the
         *     auth context (:98-107) — still 200, never surfaced as an error.
         *
         *     Client contract 1.2: this is the client's "who am I" read. `id` is
         *     the caller's user id, `name` the display name, `email`, `avatar` (a
         *     URL, absolute or relative to the deployment origin such as
         *     `/avatars/{project_id}/{file}`; "" when none is set) and `personal_project_id` — the project
         *     a client opens by default. `personal_project_id` is "" while the
         *     account's personal project is still being provisioned (a fresh
         *     account's first read starts it); a client polls until it is set.
         */
        get: operations["getCurrentAuthor"];
        put?: never;
        post?: never;
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/social/pin/prompt_lib/{project_id}/{entity_type}/{entity_id}": {
        parameters: {
            query?: never;
            header?: never;
            path: {
                entity_id: string;
                entity_type: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        get?: never;
        put?: never;
        /**
         * Pin an entity for the project
         * @description Store one shared pin per project, entity type, and entity identifier.
         *     Repeated requests update the last pinner and timestamp.
         *     Conversation pins require the caller's existing chat detail access.
         *     NOTE(W2): internal/infra/db/repos/social_pins.go:73 implements the shared
         *     centry.social_pins key defined by migrations/shared/0064_centry_social_pins.sql.
         *
         *     Client contract 1.4 (entity_type `conversation`, entity_id the
         *     conversation's id): the pin is the project's, shared by its
         *     members, and shows as `is_pinned` on the conversation's list row. A
         *     new pin re-delivers that row in the `changes_since` delta of every
         *     member who can see the conversation, so a pin set in the web app
         *     reaches the caller's devices and the other way round. A conversation
         *     the caller cannot see answers 404 and pins nothing.
         */
        post: operations["pinEntity"];
        /**
         * Remove a shared project pin
         * @description Remove the project pin regardless of which member last pinned it.
         *     Repeated requests succeed. Conversation access is required before removal.
         *     NOTE(W2): internal/infra/db/repos/social_pins.go:137 uses the canonical shared key.
         *
         *     Client contract 1.4: removing a conversation pin re-delivers the
         *     conversation's list row (`is_pinned: false`) in the `changes_since`
         *     delta; a repeated unpin removes nothing and re-delivers nothing.
         */
        delete: operations["unpinEntity"];
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
    "/telemetry/client": {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        get?: never;
        put?: never;
        /**
         * Report a client error
         * @description One error report from the web application, the desktop or the
         *     mobile app (ADR-0058 section 12). The client scrubs the report first
         *     (libs/ts/client-core); the server validates it, rate-limits the
         *     sender and scrubs every free-text field again: home-directory paths
         *     become `~`, URL queries and fragments are removed, bearer tokens,
         *     JWTs, long opaque tokens and credential parameters are replaced, and
         *     a field that still holds a credential of the platform secret rules
         *     is dropped. A field over its bound, a route that is not a route
         *     template and a breadcrumb outside the allowlist are dropped and
         *     counted; the report is kept (`dropped_fields`).
         *
         *     WHO MAY SEND. A browser session (web) or a native device session (the
         *     kind of its platform). A personal access token and every other
         *     credential, and a kind whose `client_telemetry` policy is
         *     `forbidden`, are refused with 403 `telemetry_forbidden`; the kind
         *     comes from the credential, never from the body. `level` (absent reads
         *     as `errors`) above the policy's level is 403
         *     `telemetry_level_not_allowed`.
         *
         *     BOUNDS. Body 16 KiB (413), message 1 KiB, stack 8 KiB, error class
         *     128 bytes, versions 64 bytes, route 256 bytes, 20 breadcrumbs (the
         *     newest kept). Rate limit per user and per client address (429 with
         *     `Retry-After`). The report is never echoed and never a security
         *     signal. NOTE(W2): internal/api/v2/telemetry/handler.go:204.
         */
        post: operations["reportClientError"];
        delete?: never;
        options?: never;
        head?: never;
        patch?: never;
        trace?: never;
    };
}
export type webhooks = Record<string, never>;
export interface components {
    schemas: {
        /** @description ADR-0050 decision 6: an agent version's avatar pack. Each slot names one uploaded media file for one state; only `still` is required, and a client animates a state with no slot from the still with the default motion pack. Lottie and Rive are not accepted. */
        AgentAvatarPackV1: {
            /** @description The document version. Always `elitea.avatar_pack/v1`. */
            schema: string;
            slots: {
                error?: components["schemas"]["AgentAvatarSlot"];
                idle?: components["schemas"]["AgentAvatarSlot"];
                speaking?: components["schemas"]["AgentAvatarSlot"];
                still: components["schemas"]["AgentAvatarSlot"];
                success?: components["schemas"]["AgentAvatarSlot"];
                thinking?: components["schemas"]["AgentAvatarSlot"];
                waiting?: components["schemas"]["AgentAvatarSlot"];
                waking?: components["schemas"]["AgentAvatarSlot"];
                working?: components["schemas"]["AgentAvatarSlot"];
            };
        };
        /** @description One avatar pack slot. `still` takes PNG, JPEG, WebP or SVG; the other slots take a still, an animated WebP, or a muted MP4 (H.264) or WebM (VP9 or AV1). Every animation is at most 4 s, 512 px and 2 MiB, and an animated WebP loops forever. */
        AgentAvatarSlot: {
            /** @description The model that generated the file, when it was generated. */
            generated_by?: string;
            /** @description Derived from the url's extension on every write (image/png, image/jpeg, image/webp, image/svg+xml, video/mp4, video/webm); a value the client sends is ignored. */
            media_type?: string;
            /** @description The still a video shows before it plays and under reduced motion. Required for MP4 and WebM; dropped for any other file. */
            poster_url?: string;
            /** @description `/api/v2/agent_media/{project_id}/{sha256}.{ext}`, the url the upload or the generation answered. */
            url: string;
        };
        /** @description NOTE(W2): internal/domain/contextview/contextview.go, Parse. */
        AgentContextSettings: {
            /** @description Stored and validated; the notes come with turn taking (issue 1611). */
            activity_notes?: boolean;
            /** @description One of full, since_joined, addressed_only, none (validated by Main, no enum: the values collide with generated constants). Which visible messages of the conversation the agent sees (ADR-0050 decision 9b). full: all of them. since_joined: what was said after the agent joined, and its own answers. addressed_only: messages addressed to it, its own answers, and the messages those replied to. none: the current message only. */
            history?: string;
            /** @description One of party, none. party: side talk the agent wrote or was addressed in. none: no side talk. Side talk between two other agents is never in its view. */
            include_side_talk?: string;
        };
        /**
         * @description ADR-0037 decision 5: the intended cloud agent, as a conversational builder produces it. It is NOT the database passthrough (ApplicationVersionDetail); the review form maps it onto the reviewed create-application body. Served as JSON Schema by getAgentSchema and compiled into the validator both draft routes run before they answer (internal/api/v2/drafts/schema.go), so this component is the one source. No `nullable`, so it is valid JSON Schema as written; its one $ref (`soul`, to the self-contained AgentSoulV1) is inlined by the schema route.
         * @example {
         *       "name": "Incident Triager",
         *       "description": "Sorts new incidents by severity and names the owning team.",
         *       "instructions": "## Role\nYou triage incidents. Read the report, assign a severity, name the owning team.",
         *       "welcome_message": "What broke?",
         *       "conversation_starters": [
         *         "Triage this page",
         *         "Summarise the last hour"
         *       ]
         *     }
         */
        AgentDefinition: {
            conversation_starters?: string[];
            description: string;
            /** @description The agent's system prompt, in Markdown. */
            instructions: string;
            /** @description The model the agent runs on. Absent means the project default. */
            llm_settings?: {
                max_tokens?: number;
                model_name?: string;
                /**
                 * @description ADR-0038 decision 1. auto lets the runtime choose per step; off asks for no thinking. Absent means auto on a model whose catalogue row declares a reasoning_control.
                 * @enum {string}
                 */
                reasoning_effort?: "auto" | "high" | "low" | "max" | "medium" | "off" | "xhigh";
                temperature?: number;
            };
            /** @description A short, specific name. */
            name: string;
            /** @description References to existing project skills. */
            skills?: {
                /** Format: uuid */
                id: string;
                name?: string;
            }[];
            /** @description The agent's persona (ADR-0050 decision 1a). The schema route serves it inlined, so the served schema stays self-contained. */
            soul?: components["schemas"]["AgentSoulV1"];
            /** @description References to existing project toolkits. Attaching them is a human step in review. */
            tools?: {
                /** Format: uuid */
                id: string;
                name?: string;
                type?: string;
            }[];
            variables?: {
                name: string;
                value?: string;
            }[];
            welcome_message?: string;
        };
        /** @description NOTE(W2): internal/infra/db/repos/agent_memory.go, AgentMemoryEntry. */
        AgentMemoryEntry: {
            /** Format: uuid */
            application_id: string;
            content: string;
            conversation_uuid: string | null;
            /** Format: date-time */
            created_at: string;
            execution_id: string | null;
            /** @description Every version, newest first. Only on the single-entry read. */
            history?: components["schemas"]["AgentMemoryEntryVersion"][];
            /** Format: uuid */
            id: string;
            kind: components["schemas"]["AgentMemoryKind"];
            /** Format: uuid */
            message_id: string | null;
            pinned: boolean;
            status: components["schemas"]["AgentMemoryStatus"];
            /**
             * Format: uuid
             * @description The person the entry is about. Visible only to that person and the agent's managers.
             */
            subject_user_id: string | null;
            /** Format: date-time */
            updated_at: string;
            version: number;
            /** @enum {string} */
            written_by_kind: "agent" | "person";
            /** Format: uuid */
            written_by_user_id: string | null;
        };
        /** @description NOTE(W2): internal/infra/db/repos/agent_memory.go, AgentMemoryVersion. */
        AgentMemoryEntryVersion: {
            content: string;
            /** Format: date-time */
            created_at: string;
            kind: components["schemas"]["AgentMemoryKind"];
            pinned: boolean;
            status: components["schemas"]["AgentMemoryStatus"];
            version: number;
            /** @enum {string} */
            written_by_kind: "agent" | "person";
            /** Format: uuid */
            written_by_user_id: string | null;
        };
        /** @enum {string} */
        AgentMemoryKind: "fact" | "preference" | "episode" | "cursor";
        /** @description NOTE(W2): internal/api/v2/agentmemory/handler.go, List. */
        AgentMemoryList: {
            /** @description The caller may approve or reject pending entries. */
            can_approve: boolean;
            /** @description The caller may delete any entry and clear the memory. */
            can_delete: boolean;
            /** @description The caller may edit, pin and archive any entry. */
            can_manage: boolean;
            /** @description The caller turned off "remember things about me" for this agent. */
            opted_out: boolean;
            /** @description The names of the people the rows are about or were written by, by user id. A user without a name is left out. */
            people: {
                /** Format: uuid */
                id: string;
                name: string;
            }[];
            rows: components["schemas"]["AgentMemoryEntry"][];
            total: number;
        };
        /** @description NOTE(W2): internal/api/v2/agentmemory/handler.go, writeError. */
        AgentMemoryRefusal: {
            /** @enum {string} */
            code: "not_found" | "memory_change_forbidden" | "memory_entry_invalid";
            error: string;
        };
        /** @description NOTE(W2): internal/domain/agentmemory/agentmemory.go, Parse. */
        AgentMemorySettings: {
            enabled?: boolean;
            recall?: {
                max_entries?: number;
                max_tokens?: number;
            };
            /**
             * @description auto_attended: active when a person started the turn and nothing came from tool output, else pending (always active in a personal project). auto: always active. review: always pending until a person approves. off: recall only.
             * @enum {string}
             */
            write?: "auto_attended" | "auto" | "review" | "off";
        };
        /** @enum {string} */
        AgentMemoryStatus: "pending" | "active" | "archived";
        /**
         * @description The heartbeat block of an agent version (ADR-0050 decision 2), meta.proactivity. The heartbeat reads the block of the agent's published release, never of a draft. Every field is optional; an empty object is mode heartbeat with the defaults.
         * @example {
         *       "mode": "heartbeat",
         *       "interval": "1h",
         *       "quiet_hours": "22:00-07:00 Europe/Berlin",
         *       "watch": [
         *         {
         *           "kind": "conversation"
         *         },
         *         {
         *           "kind": "schedule_note"
         *         }
         *       ],
         *       "act_target": "home_thread",
         *       "limits": {
         *         "wakes_per_day": 24,
         *         "acts_per_day": 4,
         *         "spend_per_day_usd": 2
         *       }
         *     }
         */
        AgentProactivity: {
            /**
             * @description Where an act runs. Default home_thread. workspace_thread is not available in v1 (422).
             * @enum {string}
             */
            act_target?: "home_thread" | "new_conversation";
            /** @description Whole minutes from 15m to 24h, as a Go duration ("1h", "30m"). Default 1h. */
            interval?: string;
            /** @description A whole percentage of the interval from 0 to 50, as a number or "10%". Default 10. */
            jitter?: number | string;
            /** @description The agent's daily envelope. The platform's maximums (section proactivity) apply when they are lower; a personal project also has its own act limit. */
            limits?: {
                /** @description Default 4. */
                acts_per_day?: number;
                /** @description The triage and the runs it starts. Default 2.0. */
                spend_per_day_usd?: number;
                /** @description Default 24. */
                wakes_per_day?: number;
            };
            /**
             * @description off (the default when the block is absent) or heartbeat.
             * @enum {string}
             */
            mode?: "off" | "heartbeat";
            /** @description "HH:MM-HH:MM Zone" with an IANA zone, for example "22:00-07:00 Europe/Berlin". No wake starts inside the window. */
            quiet_hours?: string;
            /** @description What a wake reads. Default conversation and schedule_note. toolkit_read names a read-only tool for the triage; v1 lists it in the digest and does not call it. */
            watch?: {
                /** @description conversation, schedule_note or toolkit_read. */
                kind: string;
                tool?: string;
            }[];
        };
        AgentScorecard: {
            approval_rejections_30d: number;
            breaker_trips_7d: number;
            cap_reached_30d: number;
            certification_state: string;
            /** Format: date-time */
            computed_at: string;
            /** Format: date */
            day: string;
            failed_30d: number;
            failure_rate_30d: number;
            guardrail_hits_30d: number;
            /** Format: date-time */
            last_used_at: string | null;
            project_median_spend_usd: number;
            runs_30d: number;
            spend_30d_usd: number;
            thumbs_down_30d: number;
            thumbs_up_30d: number;
            unused_days: number | null;
        };
        /**
         * @description ADR-0050 decision 1a: an agent version's soul document, the JSON form of a `SOUL.md` file (YAML front matter holding every key but `body`, then `body` as the markdown after the closing `---`). It shapes how the agent speaks and behaves and GRANTS NOTHING: no key names a tool, a toolkit, a credential, a secret, a permission or a scope, and Main refuses an unknown key outright (400 `soul_capability_key` for a capability-shaped one, `soul_invalid` for any other), so a soul can never be read as a grant. At most 16384 bytes of text: the UTF-8 bytes of every string value (keys not counted) are summed, which reads the same in every client and in SOUL.md (400 `soul_too_large`). Prompt order: platform system text, organization guardrails, the soul, the instructions, recalled memory. `proactive_goals` is not put into the prompt; the heartbeat reads it. Self-contained (no $ref, no `nullable`) so it is valid JSON Schema as written.
         * @example {
         *       "schema": "elitea.soul/v1",
         *       "display_name": "Mira",
         *       "pronouns": "they/them",
         *       "role": "Release coordinator",
         *       "voice": [
         *         "concise",
         *         "warm",
         *         "direct"
         *       ],
         *       "values": [
         *         "safety before speed",
         *         "cite sources"
         *       ],
         *       "boundaries": [
         *         "never merges without a green CI"
         *       ],
         *       "relationships": [
         *         {
         *           "agent": "ci-doctor",
         *           "stance": "delegate failing builds"
         *         }
         *       ],
         *       "proactive_goals": [
         *         "watch release branches for red CI"
         *       ],
         *       "body": "Mira has run release trains for years. Short sentences; no exclamation marks."
         *     }
         */
        AgentSoulV1: {
            /** @description Free-form markdown, the text after the front matter of SOUL.md. The whole soul's 16384-byte text bound (every string value, `schema` included) is the tighter limit in practice. */
            body?: string;
            /** @description What the agent declines or always escalates. */
            boundaries?: string[];
            /** @description The name shown in chat; it may differ from the agent's name. */
            display_name?: string;
            /** @description Read only by the heartbeat (ADR-0050 decision 2); not part of the prompt. */
            proactive_goals?: string[];
            pronouns?: string;
            /** @description How the agent treats other agents and people. */
            relationships?: {
                /** @description A registry id or a name. */
                agent: string;
                stance: string;
            }[];
            /** @description One line, shown in the participant list. */
            role?: string;
            /**
             * @description The document version. Always `elitea.soul/v1`.
             * @enum {string}
             */
            schema: "elitea.soul/v1";
            values?: string[];
            voice?: string[];
        };
        /** @description NOTE(W2): internal/domain/toolenvelope/toolenvelope.go, Parse. Every control only narrows the tools the agent already has. */
        AgentToolEnvelope: {
            /** @description The tools a sub-agent of this agent may be given, writes included. Absent is the read-only tools. A spawn_agent call whose profile.tools names another is refused with SUBAGENT_TOOL_NOT_GRANTED. */
            subagent_tools?: string[];
            /** @description The most calls of one tool in a turn, keyed "<toolkit>/<tool>" (the toolkit by its name in the agent or by its type; "*" for every tool of the toolkit). The lowest matching limit and the platform's agents.max_tool_limit apply; the call past it does not run and answers tool_limit_reached. */
            tool_limits?: {
                [key: string]: number;
            };
            /** @description The tools the agent may use in a turn nobody waits on (a turn another agent handed it). Absent is the read-only tools; a tool that writes needs the platform's agents.unattended_tools_allowlist too. Empty is no tool. */
            unattended_tools?: string[];
        };
        AgentWorkforceAgent: {
            /** Format: uuid */
            application_id: string;
            application_name: string;
            /**
             * Format: date-time
             * @description The workforce policy hired the agent (it is on probation until a manager keeps it).
             */
            auto_hired_at: string | null;
            /**
             * Format: uuid
             * @description Null for an agent without this owner.
             */
            business_owner_id: string | null;
            /** @description The caller holds agents.workforce.manage here (only on getAgentWorkforce). */
            can_manage?: boolean;
            /**
             * @deprecated
             * @description Deprecated duplicate of is_workforce_manager, kept for one release for older mobile and desktop builds. Removed in the next release.
             */
            is_hr_agent?: boolean;
            /** @description The caller owns the agent (only on getAgentWorkforce). */
            is_owner?: boolean;
            is_workforce_manager: boolean;
            legal_hold: boolean;
            /** @description active, retired or deleted. */
            lifecycle_state: string;
            /**
             * Format: date-time
             * @description The agent's owners left the project; it is offered for reassignment.
             */
            orphaned_since: string | null;
            /**
             * Format: date-time
             * @description When an agent manager kept or undid the automatic hire.
             */
            probation_reviewed_at: string | null;
            /**
             * Format: date-time
             * @description Until when an agent manager can undo the automatic hire.
             */
            probation_until: string | null;
            /** Format: uuid */
            project_id: string;
            /** Format: date-time */
            purge_after: string | null;
            /** Format: date-time */
            reinstate_until: string | null;
            /** Format: date-time */
            retired_at: string | null;
            /** Format: uuid */
            retired_by: string | null;
            risk_tier: string;
            /** @description The latest scorecard (only on getAgentWorkforce). */
            scorecard?: components["schemas"]["AgentScorecard"] | null;
            /**
             * Format: uuid
             * @description The active suspension, null for none.
             */
            suspension_id: string | null;
            suspension_source: string;
            /**
             * Format: uuid
             * @description Null for an agent without this owner.
             */
            technical_owner_id: string | null;
            /** @description The watch flag. */
            under_review: boolean;
            /** Format: date-time */
            under_review_since: string | null;
        };
        /** @description The exact narrowing of a demotion. Every field only takes away. */
        AgentWorkforceNarrowing: {
            /** @description Set the memory write mode to review. */
            memory_review?: boolean;
            /** @description Turn the heartbeat off. */
            proactivity_off?: boolean;
            /** @description can_propose_agents and/or can_review_agents. */
            remove_capabilities?: string[];
            /** @description Drop the agent as the lead of every conversation it leads. */
            remove_lead?: boolean;
            remove_toolkit_ids?: string[];
            /** @description Keep only toolkits of these types (an allowlist; empty is no ceiling). */
            toolkit_type_ceiling?: string[];
        };
        AgentWorkforceNesting: {
            /** Format: uuid */
            application_id: string;
            name: string;
        };
        AgentWorkforceProposal: {
            /** Format: date-time */
            appeal_decided_at: string | null;
            /** Format: uuid */
            appeal_decided_by_user_id: string | null;
            appeal_note: string | null;
            appeal_reason: string | null;
            /** @description open, granted or upheld. */
            appeal_state: string | null;
            /** Format: date-time */
            appealed_at: string | null;
            /** Format: uuid */
            appealed_by_user_id: string | null;
            /**
             * Format: uuid
             * @description The agent the proposal is about; the hired agent of a feedback_report. Null for a hire_listing (no agent yet).
             */
            application_id: string | null;
            application_name: string;
            /** @description What applying the stage changed (the reinstate and appeal reversal read it). */
            applied: {
                [key: string]: unknown;
            } | null;
            /** Format: date-time */
            created_at: string;
            /** Format: date-time */
            decided_at: string | null;
            /** Format: uuid */
            decided_by_user_id: string | null;
            decision_note: string | null;
            /** @description The latest scorecard when the proposal was made. */
            evidence: {
                [key: string]: unknown;
            } | null;
            evidence_digest: string;
            execution_id: string | null;
            /** Format: uuid */
            id: string;
            /** @description dismiss or demote (the ladder), hire_listing (a workforce manager proposes hiring a Marketplace listing version) or feedback_report (a workforce manager's drafted report on a hired agent). */
            kind: string;
            /**
             * Format: uuid
             * @description The Marketplace listing of a hire_listing or feedback_report.
             */
            listing_id: string | null;
            /**
             * Format: uuid
             * @description The listing version to hire, or the version the hired agent was installed from.
             */
            listing_version_id: string | null;
            narrowing: components["schemas"]["AgentWorkforceNarrowing"];
            owner_comment: string | null;
            /** @description What a Marketplace kind carries. A hire_listing has mode (install or fork), bindings_hint ([{requirement_key, toolkit_id}]), listing_name, version_name, tier, has_write_tools and required_types. A feedback_report has outcome, reason_code, scorecard (the platform-filled summary), listing_name and hired_agent_id; its text is the rationale. Empty for the ladder. */
            payload: {
                [key: string]: unknown;
            };
            /** @description The rule of a stage the workforce policy applied or noticed (source policy). */
            policy_rule: string | null;
            /** Format: uuid */
            project_id: string;
            /** Format: uuid */
            proposed_by_user_id: string | null;
            /**
             * Format: uuid
             * @description The workforce manager that proposed it.
             */
            proposer_application_id: string | null;
            rationale: string;
            /** @description person, workforce_manager or policy (the project's automatic dismissal policy). */
            source: string;
            /** @description watch, demote, suspend, retire or delete. For a feedback_report, the stage the report is about. Empty for a hire_listing. */
            stage: string;
            /** @description proposed, asked_owner, approved or rejected. */
            status: string;
        };
        /** @description NOTE(W2): internal/api/v2/agentworkforce/handler.go, writeError. code is one of not_found, workforce_invalid, workforce_forbidden, workforce_guard_refused, workforce_proposal_open, workforce_state_conflict, workforce_confirm_nested, workforce_legal_hold, workforce_retention_pending, workforce_reinstate_closed, workforce_appeal_closed. */
        AgentWorkforceRefusal: {
            code: string;
            error: string;
            message: string;
            /** @description With workforce_confirm_nested, the agents that nest it. */
            nested_by?: components["schemas"]["AgentWorkforceNesting"][];
            /**
             * Format: date-time
             * @description With workforce_retention_pending.
             */
            purge_after?: string | null;
            /** Format: uuid */
            workforce_proposal_id?: string;
        };
        /** @description NOTE(W2): internal/domain/applications/types.go:15-50 — required set = json tags WITHOUT omitempty (id, name, tags, created_at, owner_id, is_forked, meta, has_interrupt) PLUS updated_at, whose omitempty is ineffective on a time.Time (always marshaled; zero sentinel when unscanned). Every other omitempty field is optional (absent when zero-valued). */
        Application: {
            /**
             * @description The agent tiers the row's default version uses, itself included (a pipeline uses none of its own), walked with the same composition check an attach runs. A version the check refuses for its agent tiers reports `max_agent_nesting_tiers`. Absent when the tiers cannot be stated (a version refused for another bound, one that cannot be read, or a walk that ran out of time); the attach check stays the gate. Only with `include_nesting_tiers=true` (issue 3542).
             * @example 2
             */
            readonly agent_subtree_tiers?: number;
            agent_type?: string;
            authors?: components["schemas"]["Author"][];
            /** Format: date-time */
            created_at: string;
            /** Format: uuid */
            created_by?: string;
            description?: string;
            /** Format: uuid */
            folder_id?: string;
            has_interrupt: boolean;
            /**
             * @description True when the agent's default version has Swarm Mode on (its `meta.internal_tools` lists `swarm`), the version the + Agent menu attaches. Such an agent cannot be attached as a tool of another agent or pipeline: the relation write answers 400 `agent.swarm_tool_refused`, and a client shows the row disabled with the reason (issue 3425). Only the list fills it; absent reads as false.
             * @example false
             */
            readonly has_swarm?: boolean;
            icon?: string;
            /** Format: uuid */
            id: string;
            is_forked: boolean;
            /** @description The stable identity of the agent inside its project (ADR-0070): 1 to 64 characters, lower-case letters, digits, `-` and `_`, unique in the project. Null when the agent has none. A copy (an import, a clone, a fork, an install) has none. */
            key?: string | null;
            /**
             * @description The most agent tiers on one path, the root included (shared contract application-composition-limits-v1.json). An agent or pipeline root counts as one tier, so a candidate fits as a tool when `1 + agent_subtree_tiers <= max_agent_nesting_tiers`. Only with `include_nesting_tiers=true`.
             * @example 6
             */
            readonly max_agent_nesting_tiers?: number;
            meta: {
                [key: string]: unknown;
            } | null;
            metadata?: {
                [key: string]: unknown;
            };
            name: string;
            /** Format: uuid */
            owner_id: string;
            /** Format: uuid */
            project_id?: string;
            status?: string;
            /** @description Tag NAMES, deduplicated and sorted, taken from every version of the application (repos/applications.go List, tagsExpr). ALWAYS present: an application with no tags carries an empty array, not null and not an absent key (issue 841). Only the LIST response fills it; Get and Create build their own maps. */
            tags: string[];
            type?: string;
            /**
             * Format: date-time
             * @description When the agent last changed. ALWAYS present despite the omitempty tag — encoding/json never omits struct types. It used to be the zero sentinel "0001-01-01T00:00:00Z" on every row, because `applications` had no such column and nothing scanned one: migrations/tenant/0134 adds it and every write stamps it inside the statement that makes the change — a rename, a version save, a new version, a version delete and a default-version change (repos/applications.go). A request that changes nothing does not move it.
             */
            updated_at: string;
        };
        /** @description NOTE(W2): Create response map, internal/api/v2/applications/handler.go:465-478. version_details and versions (a single-element echo of version_details) appear only when the request carried a `versions` array (:374-463). */
        ApplicationCreatedResponse: {
            /** Format: date-time */
            created_at: string;
            description: string;
            icon: string;
            /** Format: uuid */
            id: string;
            name: string;
            /** Format: uuid */
            owner_id: string;
            type: string;
            version_details?: components["schemas"]["ApplicationVersionDetail"];
            versions?: components["schemas"]["ApplicationVersionDetail"][];
        };
        ApplicationCreateRequest: {
            description?: string;
            icon?: string;
            name?: string;
            type?: string;
            /** @description Only versions[0] is honoured; it seeds the first version (internal/api/v2/applications/handler.go:374-463). */
            versions?: components["schemas"]["VersionWriteRequest"][];
        } & {
            [key: string]: unknown;
        };
        /** @description NOTE(W2): Get response map, internal/api/v2/applications/handler.go:121-139. version_details is present only when the application has at least one version whose detail row loads (:132-137). */
        ApplicationDetail: {
            /** Format: date-time */
            created_at: string;
            description: string;
            icon: string;
            /** Format: uuid */
            id: string;
            name: string;
            /**
             * Format: uuid
             * @description Populated from applications.created_by.
             */
            owner_id: string;
            version_details?: components["schemas"]["ApplicationVersionDetail"];
            versions: components["schemas"]["ApplicationVersionSummary"][];
        };
        /** @description NOTE(W2): internal/domain/applications/types.go:86-92 (ListResponse), marshaled directly by List (internal/api/v2/applications/handler.go:101-107). */
        ApplicationList: {
            facets?: components["schemas"]["ApplicationListFacets"];
            page: number;
            page_size: number;
            rows: components["schemas"]["Application"][];
            total: number;
            total_pages: number;
        };
        /** @description The counts behind the Workshop's status and origin filters. Each count honours every list filter except the status and origin filters themselves (internal/domain/applications/types.go ListFacets). */
        ApplicationListFacets: {
            /** @description Agents per origin (`own`, `installed`, `forked`); only origins that occur are keys. `installed` is an agent hired from the Marketplace with a read-only definition (ADR-0051). */
            origins: {
                [key: string]: number;
            };
            /** @description Agents per publish state (`draft`, `published`); only states that occur are keys. */
            statuses: {
                [key: string]: number;
            };
            /** @description Installed and forked agents whose listing has a newer hireable version than the one they came from. */
            update_available?: number;
        };
        /** @description NOTE(W2): internal/api/v2/applicationskills/handler.go:45-51, CurrentApplicationSkill. */
        ApplicationSkillAttachment: {
            description: string;
            icon_meta?: components["schemas"]["ProjectIconMeta"];
            name: string;
            /** Format: uuid */
            skill_id: string;
            /**
             * Format: uuid
             * @description NULL when the attachment names a version the skill no longer has. Read it together with `version_missing`.
             */
            version_id?: string | null;
            /** @description True when entity_skill_mapping points at a version that is gone. The row is still listed, because hiding it would report the agent as having no skill at all. */
            version_missing: boolean;
            version_name: string;
        };
        /**
         * @description NOTE(issue 621): ONE body answers two clients on this path, and the deployment decides which half is real.
         *     `items`, `total`, `page`, `page_size` and `total_pages` are the published contract, which apps/elitea-web reads through shared/api/unwrap.ts. `skills` and `max_skills` are the shape apps/elitea-ui reads. The reviewed route (internal/api/v2/applicationskills, currentApplicationSkillsResponse) has emitted all seven keys since issue 395 — before it carried the first five, turning ELITEA_APPLICATION_SKILLS_ENABLED on gave the web client a body with no `items` key, which unwrapList reports as an unrecognised shape and renders as "no skills".
         *     The compatibility handler this route replaces emits the five keys only. A client reads the union.
         */
        ApplicationSkillsList: components["schemas"]["SkillsList"] & {
            /** @description How many skills one agent version may attach. */
            max_skills?: number;
            /** @description The attachment view of the SAME rows `items` carries. The two halves are built from one row set and cannot disagree. */
            skills?: components["schemas"]["ApplicationSkillAttachment"][];
        };
        /** @description NOTE(W2): Update response map, internal/api/v2/applications/handler.go:575-611. */
        ApplicationUpdatedResponse: {
            /** Format: date-time */
            created_at: string;
            description: string;
            icon: string;
            /** Format: uuid */
            id: string;
            name: string;
            /** Format: uuid */
            owner_id: string;
            version_details?: components["schemas"]["ApplicationVersionDetail"];
        };
        ApplicationUpdateRequest: {
            description?: string;
            icon?: string;
            name?: string;
            version?: {
                /** Format: uuid */
                id: string;
                instructions?: string;
                name?: string;
            } & {
                [key: string]: unknown;
            };
        } & {
            [key: string]: unknown;
        };
        /** @description NOTE(W2): union of the version-detail maps the handlers emit. Field presence varies by endpoint (hence the minimal required set): fetchVersionDetails always adds created_at/agent_type/instructions/ welcome_message/llm_settings/meta/conversation_starters/ pipeline_settings/author_id/author/tools/tags/variables (internal/api/v2/applications/handler.go). The application and version create paths return that same stored pipeline-settings and tag state. The author object contains id, email, and name from auth_core__user. UpdateVersion emits a smaller subset without created_at, author, or tools. Fork adds is_forked and omits pipeline_settings. The import detail map has no is_forked and omits created_at, but carries meta, variables, and tags from the canonical stores. Public application details omit variables, created_at, author, and is_forked. Empty-vs-missing: instructions and welcome_message are always present as "" when the DB column is NULL (COALESCE / pointer deref to "" in applications/handler.go). */
        ApplicationVersionDetail: {
            agent_type?: string;
            /** Format: uuid */
            application_id: string;
            author?: components["schemas"]["Author"];
            /** Format: uuid */
            author_id?: string;
            /** @description ADR-0050 decision 6: the version's avatar pack, or null when it has none (the client then reads `meta.icon_meta`). Served by the version-detail read and both write echoes. */
            avatar_pack?: components["schemas"]["AgentAvatarPackV1"] | null;
            conversation_starters?: components["schemas"]["ConversationStarters"];
            /** Format: date-time */
            created_at?: string;
            /** @description Client contract 2.8. True when the version is switched out of the chat's Auto-discovery. Read-only here: a save of the version keeps the stored value; setVersionDiscovery writes it. */
            readonly discovery_off?: boolean;
            /** @description Client contract 2.9. True when the description of the agent or the pipeline does not say what it does (empty, under 20 characters, the name again, or placeholder words), so that a chat's Auto-discovery finds the item only by search. Absent when the server could not read the description. */
            readonly discovery_weak_description?: boolean;
            /**
             * Format: uuid
             * @description The version's id.
             */
            id: string;
            instructions?: string;
            is_forked?: boolean;
            llm_settings?: components["schemas"]["LlmSettings"];
            meta?: components["schemas"]["VersionMeta"] | null;
            name: string;
            /** @description NOTE(#898): `meta.notes`, surfaced beside `meta` as the legacy runtime's `hydrate_notes_from_meta` surfaces it. Always a string on the version-detail read and on the two write echoes ("" when the version carries no notes); absent from the other version maps (import, fork, the public catalogue detail), which do not build their response through these two helpers. */
            notes?: string;
            pipeline_settings?: components["schemas"]["PipelineSettings"];
            /** @description ADR-0050 decision 1a: the version's soul document, or null when it has none. Served by the version-detail read and both write echoes. */
            soul?: components["schemas"]["AgentSoulV1"] | null;
            status: string;
            tags?: components["schemas"]["VersionTag"][];
            tools?: components["schemas"]["VersionToolRef"][];
            variables?: components["schemas"]["VersionVariable"][];
            welcome_message?: string;
        };
        /** @description NOTE(W2): getVersions row map, internal/api/v2/applications/handler.go:216-243. The handler emits ALL eight keys on every row; `required` lists only the five the schema carried before issue 844, so that adding the other three stays additive for the generated fixtures rather than invalidating every existing one. */
        ApplicationVersionSummary: {
            /** @description Kept although the legacy runtime's ApplicationVersionListModel excluded it: apps/elitea-web reads it off the summary to shape the version dropdown (pages/agents/lib/editApplicationMappers.ts toVersionSummaries, and its pipeline twin). */
            agent_type: string;
            /** Format: date-time */
            created_at: string;
            /**
             * Format: uuid
             * @description The version's id.
             */
            id: string;
            /** @description The version's prompt text, always present as "" when the column is NULL (COALESCE in getVersions). Restored for issue 844 — the projection dropped it, so a client reading the prompt off the version LIST saw null on a response that otherwise looked complete. */
            instructions?: string;
            /** @description Derived, not stored: true when the owning application's meta.default_version_id names this row. Emitted since the default-version bar was wired, and read by apps/elitea-web/src/pages/{agents,pipelines}/lib/*Mappers.ts and features/agents/model/useVersionBarCommands.ts — it was simply absent from this schema, which is why those readers cast it off the wire. */
            is_default?: boolean;
            /** @description application_versions.meta, the same jsonb ApplicationVersionDetail carries. Restored for issue 844 alongside instructions; `{}` when the column is NULL. */
            meta?: components["schemas"]["VersionMeta"] | null;
            name: string;
            status: string;
        };
        /** @description The body of approveDelegationGrant. Omit it, or send `items: null`, to approve everything the approver holds access to; an empty list keeps nothing and is refused. */
        ApproveDelegationGrantRequest: {
            /** @description The items to keep, as listed in `requested_items`. */
            items?: components["schemas"]["DelegationItem"][] | null;
        };
        /** @description One file sent with a message (`item_type` `attachment_message`). `item_details.filepath` is `/{bucket}/{conversation_uuid}/{name}`; download it with downloadConversationAttachment using the last segment as the name. */
        AttachmentMessageItem: {
            /** Format: uuid */
            id: string;
            item_details: components["schemas"]["AttachmentMessageItemDetails"];
            /** @description `attachment_message`. */
            item_type: string;
            order_index: number;
        } & {
            [key: string]: unknown;
        };
        AttachmentMessageItemDetails: {
            /** @description `image` or `document`; read it, do not enumerate it. */
            attachment_type: string;
            bucket: string;
            /** @description The content chunks the model was given: a `{type: text, text}` header chunk and, for an image embedded for the model, `{type: image_url, image_url: {url: data:...}}` — a client may render that data URL as a thumbnail without a download. Empty when nothing was recorded. */
            content: {
                [key: string]: unknown;
            }[];
            /** @description `/{bucket}/{name}` — the value a chat send's `payload.attachments[].filepath` carried. */
            filepath: string;
            /** Format: uuid */
            id: string;
            item_type: string;
            /** @description The stored object name, `{conversation_uuid}/{file name}`. */
            name: string;
        } & {
            [key: string]: unknown;
        };
        /** @description NOTE(W2): internal/domain/applications/types.go:5-9 (no omitempty on any field) and the inline author maps in internal/api/v2/applications/handler.go:451, 600, 790. */
        Author: {
            email: string;
            /** Format: uuid */
            id: string;
            name: string;
        };
        /**
         * @description Client contract 1.72 (ADR-0058 decision 10, issue 2421). One typed notice for a refusal the person was shown, the same on web, desktop and mobile: the kind of control that refused, the stage for a guardrail, a support reference to give to an administrator and, for a throttle, when to try again. It names the kind only, never the detector, a finding label or a score. Parse it with client-core's `parseBlockedNotice` and word it with `blockedNoticeText`; a notice whose `kind` the client does not know is shown as the generic failure. `components/examples/BlockedNotice*` holds one example for every kind and stage: they are the fixtures of every client.
         * @example {
         *       "kind": "guardrail",
         *       "stage": "input",
         *       "reference": "3f2a9c4e8b1d6a7f0e5c2b9d4a8f1e6c",
         *       "reported": true
         *     }
         */
        BlockedNotice: {
            /**
             * @description `guardrail`: a content guardrail refused the request or the answer. `tool_denied`: a policy refused a tool call. `approval_rejected`: a person rejected a tool call. `rate_limited`: a rate limit or throttle refused the call. `budget_exceeded`: a budget refused the call. `suspended`: the agent or the run is suspended (a breaker tripped). `cap_reached`: a run cap stopped the run. `egress_refused`: an outbound host or volume limit refused a request. `access_denied`: authorization refused the request. More kinds may be added: a client treats an unknown kind as no notice, so it reads this object with `parseBlockedNotice` and never validates it strictly against this enum (an unknown kind must not cost the rest of the frame or response).
             * @enum {string}
             */
            kind: "guardrail" | "tool_denied" | "approval_rejected" | "rate_limited" | "budget_exceeded" | "suspended" | "cap_reached" | "egress_refused" | "access_denied";
            /** @description The administrator's display name of the control, present only when the tenant allows it to be shown. Untrusted text: render it as plain text. */
            policy?: string;
            /** @description The support reference: a random 128-bit value as 32 lower-case hex characters that the person can give to an administrator, who resolves it to the security signal (or the window that folded it). It is never the event id. Absent when the server has none. */
            reference?: string;
            /** @description True when the tenant's disclosure policy says that refusals are reported. It does not depend on this refusal, so it says nothing about what escalates. */
            reported: boolean;
            /**
             * Format: int32
             * @description Seconds until a throttled call may be tried again; only with `rate_limited`.
             */
            retry_after?: number;
            /**
             * @description Only with `guardrail`: `input` (the request to the model) or `output` (the answer).
             * @enum {string}
             */
            stage?: "input" | "output";
        };
        /** @description A brand pack conforming to https://elitea.ai/schemas/brand-pack/1.json. NOTE(W2): mirrors internal/api/v2/branding/pack.go:123 field for field (the Go mirror of apps/elitea-web/src/shared/brand/schema.ts). */
        BrandPack: {
            $schema: string;
            assets: {
                favicon: string;
                loginArt?: string;
                /** @description Raster logo for e-mail, a same-origin asset path. */
                logoEmail?: string;
                logoFull: string;
                logoMark: string;
            };
            brand: {
                hue: string;
                onBrand?: string;
            };
            id: string;
            locale: {
                dateLocale: string;
                default: string;
            };
            product: {
                docsUrl?: string;
                name: string;
                /** @description Display name outbound e-mail is sent as. */
                senderName?: string;
                shortName: string;
                /** @description Address the app's contact-support paths use. */
                supportEmail?: string;
                supportUrl?: string;
                tagline?: string;
            };
            schemes: {
                dark: {
                    [key: string]: string;
                };
                hc?: {
                    [key: string]: string;
                };
                light: {
                    [key: string]: string;
                };
            };
            shape: {
                /** @enum {string} */
                density: "comfortable" | "compact";
                radiusLg: number;
                radiusMd: number;
                radiusPill: number;
                radiusSm: number;
            };
            typography: {
                baseSize: number;
                /** @description Self-hosted faces the web app declares as @font-face. */
                fontFaces?: {
                    family: string;
                    /** @enum {string} */
                    style?: "normal" | "italic";
                    /** @description Same-origin path of an uploaded font asset. */
                    url: string;
                    weight?: string;
                }[];
                fontFamily: string;
                fontFamilyMono: string;
                scale: number;
            };
            version: string;
        };
        /**
         * @description The calendar month a budget accrues over. Derived exactly as the LLM
         *     gateway derives it (first instant of the current month, UTC) — the
         *     accumulator's key includes the period start, so a period computed any
         *     other way would look up a row that does not exist and report zero spend
         *     against a real limit.
         */
        BudgetPeriodWindow: {
            /**
             * @description The period tag, YYYYMM.
             * @example 202608
             */
            period: string;
            /**
             * @description Last day of the period, YYYY-MM-DD.
             * @example 2026-08-31
             */
            period_end: string;
            /**
             * @description First day of the period, YYYY-MM-DD.
             * @example 2026-08-01
             */
            period_start: string;
            /**
             * Format: date-time
             * @description When the accumulator rolls over to a new period row.
             */
            resets_at: string;
        };
        /**
         * @description The five COST fields — monthly_limit, effective_limit, spend, remaining
         *     and currency — are deliberately NOT in `required`. Both project-scoped
         *     reads (`getProjectBudget`, `getProjectUsage`) REMOVE them for a caller
         *     whose `can_see_amounts` is false, so requiring them would make a
         *     correct redacted response fail its own schema. Everything that is not a
         *     cost figure — the percentage, the threshold, the period — is required,
         *     because redaction never removes those.
         */
        BudgetState: components["schemas"]["BudgetPeriodWindow"] & {
            /**
             * @description Present on the project-scoped reads only. False means the five
             *     cost fields were removed from this payload; percentages, the
             *     warning threshold and the period remain.
             */
            can_see_amounts?: boolean;
            /**
             * @description Always USD. The gateway compares limits against a nano-USD
             *     counter and nothing converts, so the write path rejects any
             *     other value rather than storing a label enforcement ignores.
             * @enum {string}
             */
            currency?: "USD";
            /**
             * @description The ENFORCED ceiling. Null when the scope is unlimited — which
             *     includes a scope that has a monthly_limit but is disabled.
             */
            effective_limit?: number | null;
            /**
             * @description False marks the scope deliberately exempt: it stays unlimited
             *     whatever monthly_limit says. Stored separately from the
             *     enforcement flag so `enabled with no ceiling yet` and
             *     `deliberately exempt` do not read back as the same thing.
             */
            enabled: boolean;
            /**
             * @description Where the enforced limit came from. `explicit` is the scope's
             *     own limit. `governance_default` is the platform default budget,
             *     which holds a project that has no limit of its own: the limit
             *     is then `effective_limit`, it counts per project and not per
             *     person, and a default stored with a period other than monthly
             *     counts as monthly. `unlimited` means no limit is enforced.
             *     Only project reads report `governance_default`; a member's
             *     limit is `explicit` or `unlimited`.
             * @enum {string}
             */
            limit_source: "explicit" | "governance_default" | "unlimited";
            /** @description The AUTHORED ceiling in USD. Null means none was set. */
            monthly_limit?: number | null;
            /** @description Null when the scope is unlimited or the limit is zero. */
            percent_used: number | null;
            /** @description Null when the scope is unlimited. Never negative. */
            remaining?: number | null;
            /** @description USD accrued this period. Zero when nothing is recorded. */
            spend?: number;
            /**
             * @description Whether an accumulator row exists for this period at all, which
             *     is what separates "nothing billed yet" from "no usage data".
             */
            spend_available: boolean;
            /**
             * @description True when `percent_used` has reached `warning_pct` — the
             *     soft-alert threshold this scope resolves, which is the
             *     project's own value, else the platform value an operator set
             *     through `PUT /console/gateway/budget-alerts`, else 80.
             *
             *     The server answers it rather than each client deriving it, so a
             *     warning banner and the percentage beside it cannot disagree,
             *     and so the comparison is made once against the same resolved
             *     threshold the gateway alerts on. False whenever there is
             *     nothing to warn about: an unlimited scope, a disabled one and a
             *     zero ceiling all report a null `percent_used`.
             *
             *     It is not a cost figure and is never redacted: a member who may
             *     not see the amounts still learns the project is close to its
             *     limit.
             */
            warning_active: boolean;
            /** @description Percent-of-limit at which this scope warns. */
            warning_pct: number;
        };
        /** @description Resume a paused turn. NOTE(W2): internal/api/v2/agentexecution/route.go:201 (`currentContinuationBody`); which fields are allowed depends on the `execution_contract` (route.go:484-540). */
        ChatContinueRequest: {
            /** @description `authorize` or `skip` (agent.continue.authorization.v1, single request). */
            authorization_action?: string;
            authorization_request_id?: string;
            /** @description The single-pause decision, one the pause frame's `available_actions` offered: `approve`, `reject`, `edit`, `block_with_comment` or `answer`. */
            hitl_action?: string;
            /** @description Per-interrupt decisions for a multi-pause frame, instead of `hitl_action`. Client contract 2.10: an entry may carry `in_this_chat: true` beside `approve`, `reject` or `block_with_comment`, when listDiscoveryClearances says that its question offers that. */
            hitl_decisions?: {
                [key: string]: unknown;
            }[];
            /** @description True for `agent.continue.hitl.v1` and for a batched authorization answer. */
            hitl_resume?: boolean;
            /** @description The decision's value; its type follows the action. `approve`, `reject`: absent. `edit`: a non-empty STRING — the edited value (for a tool-call pause, the edited arguments as JSON text). `block_with_comment`: a non-empty string, the comment. `answer` (an ask_user pause): an OBJECT keyed by question id (each value the chosen option(s) or free text), or a plain string. The same rule applies to each `hitl_decisions[].value`. */
            hitl_value?: unknown;
            ignored_mcp_servers?: string[];
            mcp_tokens?: {
                [key: string]: unknown;
            };
            /**
             * Format: uuid
             * @description The paused answer's message id.
             */
            message_id: string;
            thread_id?: string;
            user_declined_mcp_servers?: string[];
            user_input?: string;
        };
        /**
         * @description A refused send, regenerate or continue. NOTE(W2): internal/api/v2/agentexecution/route.go:558 (`writeStartError`) and :601 (`writeUnsupported`). `error` is a machine code for 409 and 422 (`agent_regeneration_pending`, `agent_hitl_already_resolved`, `project_skills_limit`, `project_skills_too_large`, `project_skill_name_conflict`, `project_skill_unknown`, `project_skills_forbidden`, `agent_authorization_already_resolved`, `agent_output_limit_already_resolved`, `unsupported_agent_execution`, `agent_target_required`) and a message otherwise; the idempotency conflict is a 409 whose `error` is the message "Agent execution request conflicts with an existing turn". A start an active suspension refuses is a 409 whose `error` equals `message` (a sentence for the person) and whose machine code is `code: execution_suspended` (client contract 1.123, internal/application/safety/suspension.go `SuspendedError.Body`); read `code`, never `error`, to recognise it.
         * @example {
         *       "error": "An administrator stopped this agent.",
         *       "code": "execution_suspended",
         *       "message": "An administrator stopped this agent.",
         *       "scope": "agent",
         *       "scope_key": "66c32f2a-cf41-4b52-9e60-419965a1015e",
         *       "suspension_id": "00000000-0000-4000-8000-010000000012",
         *       "blocked_notice": {
         *         "kind": "suspended",
         *         "reported": true
         *       }
         *     }
         */
        ChatExecutionError: {
            blocked_notice?: components["schemas"]["BlockedNotice"];
            /** @description Client contract 1.123. The typed code of a refusal that has one, for example `execution_suspended` (HTTP 409) when an active suspension covers the run (ADR-0041 decision 1; internal/application/safety/suspension.go `SuspendedError.Body`). */
            code?: string;
            error: string;
            /** @description Client contract 1.30. With `unattended_grant_refused`, the refused request field. */
            field?: string;
            message?: string;
            /** @description Client contract 1.30. With `unattended_grant_refused`, why (see LocalTurnError). */
            reason?: string;
            retryable?: boolean;
            /** @description Client contract 1.123. With `execution_suspended`, the scope of the suspension that refused the start: `platform`, `project`, `agent` or `toolkit_type`. Administrators read it; a client shows `blocked_notice` instead. */
            scope?: string;
            /** @description Client contract 1.123. With `execution_suspended`, the key of the scope (the project or agent id, or the toolkit type); absent for the platform scope. */
            scope_key?: string;
            /**
             * Format: uuid
             * @description Client contract 1.123. With `execution_suspended`, the id of the suspension.
             */
            suspension_id?: string;
            /** @description Client contract 1.30. With `unattended_grant_refused`, the refused `toolkit_name/tool_name`. */
            tool?: string;
        };
        /** @description The admitted (or replayed) turn. NOTE(W2): internal/api/v2/agentexecution/route.go:330-337, :423-430 and :550-557 (one shape for send, regenerate and continue). */
        ChatExecutionStarted: {
            command_id: string;
            /** @description True when this request admitted the turn; false when it replayed an earlier admission with the same idempotency key (the same `execution_id` and `events_url` come back). */
            created: boolean;
            /** @description The turn's event stream, ALWAYS a same-origin absolute path (`/api/v2/executions/{project_id}/{execution_id}/events`), never a full URL. Resolve it against the deployment origin. */
            events_url: string;
            execution_id: string;
            /**
             * Format: uuid
             * @description The UUID of the assistant message group the turn writes (its `id` in the message list).
             */
            response_message_id: string;
            /** @description Equal to `execution_id` (legacy name). */
            task_id: string;
        };
        /** @description Client contract 1.53. A people-only message that was stored with no turn behind it (sendChatMessage). There is no execution, no `response_message_id` and no `events_url`: a client renders the message and waits for nothing. */
        ChatMessagePosted: {
            /** @description False when the same `question_id` was already stored (a replay); nobody is notified again. */
            created: boolean;
            /** @description The run inputs the message carried that no turn will read, because nobody was asked to run: `llm_settings`, `mcp_tokens` (when not empty), `skills`, `unattended`, `release_id`. Absent when there were none. A client may say that no agent was asked. */
            ignored?: ("llm_settings" | "mcp_tokens" | "skills" | "unattended" | "release_id")[];
            /**
             * Format: uuid
             * @description The stored message group's UUID, equal to the request's `question_id`.
             */
            message_id: string;
            /** @description Always false; the field lets a client tell this answer from ChatExecutionStarted without reading the status. */
            turn_started: boolean;
        };
        /** @description A project skill picked for one turn, by id. */
        ChatProjectSkillPick: {
            /**
             * Format: uuid
             * @description The skill's id (`listSkills`), at most 2147483647.
             */
            id: string;
            /** @enum {string} */
            source: "project";
        };
        /** @description NOTE(W2): internal/api/v2/agentexecution/route.go:183 (`currentRegenerationBody`). The path names the project and the answer. */
        ChatRegenerateRequest: {
            /** Format: uuid */
            conversation_uuid: string;
            /** Format: uuid */
            participant_id?: string;
            payload: {
                llm_settings?: {
                    [key: string]: unknown;
                };
                mcp_tokens?: {
                    [key: string]: unknown;
                };
                user_input: string;
            };
            /**
             * Format: uuid
             * @description The question being re-answered (lowercase canonical UUID).
             */
            question_id: string;
            /**
             * Format: uuid
             * @description Client generated, lowercase canonical UUID: the idempotency key of this regeneration. A retry with the same id replays it.
             */
            regeneration_id: string;
            /** @description The IANA time zone of the person's device (for example `America/New_York`), added in client contract 2.2. The agents of the turn are told the date in this zone, as a platform note beside the message that nobody sees in the chat: without it, or with a name the server does not know (or longer than 64 bytes), the date is UTC (never an error). The date of a run is fixed when the run starts and stays the same through every resume. */
            time_zone?: string;
            /** @description Absent or empty for a plain retry. One `text_message` item to regenerate from an EDITED question. */
            updated_items?: {
                content: string;
                /**
                 * Format: uuid
                 * @description The id of the question's stored text item, when the client has it.
                 */
                id?: string;
                /** @description Must be `text_message`. */
                item_type: string;
            }[];
        };
        /** @description The body of a chat send. NOTE(W2): internal/api/v2/agentexecution/route.go:143 (`currentApplicationStartBody`). The body must be ONE JSON value of at most 512 KiB. */
        ChatSendRequest: {
            /** @description ADR-0050 decision 7c — the agents this message is for, by participant id (unique). In a conversation with several agents the first answers now and the others answer after it, in order. Empty or absent: the floor decides, except that a message that mentions people (`user_ids`, `is_mentioning_everyone`) and addresses no agent is for those people alone and starts no turn (client contract 1.53). An id that is not an agent of the conversation answers 422 `addressee_not_in_conversation`. */
            addressed_to?: string[];
            /** Format: uuid */
            interaction_uuid?: string;
            /** @description `@everyone`: every project member except the sender is notified. */
            is_mentioning_everyone?: boolean;
            /** @description Required for `agent.execute.adhoc.v1` (the model and its settings); must be absent for an application turn. */
            llm_settings?: {
                [key: string]: unknown;
            };
            mcp_tokens?: {
                [key: string]: unknown;
            };
            /**
             * Format: uuid
             * @description The participant that answers. Required for `agent.execute.application.v1`; absent for a model chat (`agent.execute.adhoc.v1`).
             */
            participant_id?: string;
            payload: {
                attachments?: components["schemas"]["ChatStartAttachment"][];
                /** @description Project skills picked in the composer's `~` menu (client contract 1.19): skills of the path's project that the answering agent version does not carry. Each entry names the skill by id only. The server reads the skill's `base` version itself under the caller's permissions (`models.applications.skills.details` and folder access); no skill text is accepted from the client. A picked skill is applied to this turn, counts toward the five skills one message may name (with the `~name` skills of the message; the skills pinned to the conversation do not count toward them) and toward the 64 KiB of instructions that pinned and named skills share, and is not added to the agent's `load_skill` catalogue. Accepted by `agent.execute.application.v1` and, since skills epic 2169, by the model-chat `agent.execute.adhoc.v1` (a chat with only a model has no version, so every pick is applied to the turn). Text of a skill forked from another project that the project has not trusted reaches the model as quoted untrusted data. A repeated id, more than five entries or another `source` answers 400. */
                skills?: components["schemas"]["ChatProjectSkillPick"][];
                user_input: string;
            };
            /**
             * Format: uuid
             * @description REQUIRED, client generated, a LOWERCASE canonical UUID (`xxxxxxxx-xxxx-xxxx-xxxx-xxxxxxxxxxxx`; an upper-case spelling is refused). It is the admission idempotency key of the turn: generate it once per user message, persist it with the unsent message, and send the same value on every retry.
             */
            question_id: string;
            /**
             * Format: uuid
             * @description Runs one release of the participant's agent, published or withdrawn (listApplicationReleases). Absent runs the participant's version, which is the agent's published release when that version is published. Only for `agent.execute.application.v1`. A release that is not a release of the agent answers 404 `release_not_found`; a release whose pinned toolkits or configurations changed answers 409 `release_toolkit_drifted`; a withdrawn release of an agent with sub-agents answers 409 `release_withdrawn_dependencies_removed`, because the unpublish removed the sub-agent copies its publish made (ApplicationReleaseRefusal).
             */
            release_id?: string;
            /** @description The IANA time zone of the person's device (for example `America/New_York`), added in client contract 2.2. The agents of the turn are told the date in this zone, as a platform note beside the message that nobody sees in the chat: without it, or with a name the server does not know (or longer than 64 bytes), the date is UTC (never an error). The date of a run is fixed when the run starts and stays the same through every resume. */
            time_zone?: string;
            unattended?: components["schemas"]["ChatUnattendedRequest"];
            /** @description USER ids this message mentions (at most 64; `entity_meta.id` of a user participant, never a participant row id). `userIds` is accepted as an alias. Each project member named, except the sender, gets one `chat_user_mentioned` notification once the turn is admitted — on both execution contracts (an ad-hoc model chat notifies since client contract 1.1). An id that is not a project member is dropped silently; a replay of the same `question_id` notifies nobody again. With no `addressed_to` the message is for these people alone: it is stored and notifies them, and starts no turn (client contract 1.53). */
            user_ids?: string[];
        };
        ChatStartAttachment: {
            /** @description Exactly the `filepath` the attachment upload returned. */
            filepath: string;
            /** @description Display name; ignored by the server. */
            name?: string;
        };
        /** @description Client contract 1.30 (ADR-0045). The person's unattended grant for a cloud run. Main admits each named sensitive tool against the run's own toolkits, the withheld categories and the tier hitl rule; a refused part refuses the whole send with 422 `unattended_grant_refused` (`reason`, `field`, `tool`). Schedule and webhook runs cannot name sensitive tools. Main starts each continuation itself. NOTE(W2): internal/api/v2/agentexecution/unattended.go (`startUnattendedBody`). */
        ChatUnattendedRequest: {
            /** @description Client contract 1.37 (ADR-0049 decision 7). The hosts on which the cloud browser of a schedule's or a webhook's run may submit a form or upload a file without asking. Each entry is a lowercase DNS host name with no scheme, port, path or wildcard. A consequential or payment control always asks. A bad host refuses the grant with 422 `unattended_grant_refused` (`field` `browser_submits`). */
            browser_submits?: string[];
            chain?: components["schemas"]["UnattendedChainLimits"];
            /** @description Continue the answer when it stops at the output limit. */
            continue_output_limit?: boolean;
            /** @description Continue the run with a new turn when it stops at its step limit. */
            continue_step_limit?: boolean;
            /** @description Client contract 1.31 (ADR-0045 decision 11). Main writes a run brief with the small model and checks the goal before the chain ends as completed. Absent is true; false turns the brief and the check off for this chain. */
            goal_check?: boolean;
            /**
             * Format: uuid
             * @description Optional; Main derives a stable id from the question when absent.
             */
            grant_id?: string;
            /** @description The sensitive tools the grant approves in-line. */
            sensitive_tools?: {
                tool_name: string;
                toolkit_name: string;
            }[];
        };
        /** @description The deployment's chat attachment limits (client contract 1.1), so a client can refuse a file before uploading it; the server enforces every one of them again. Byte values are bytes. A project's storage policy may set a different per-file cap, which the upload's 400 names. NOTE(W2): internal/api/v2/discovery/document.go:60 (`AttachmentPolicy`), filled by internal/api/v2/conversations/attachment_limits.go:47 (`CurrentAttachmentLimits`). */
        ClientAttachmentPolicy: {
            /** @description Lower-case, leading-dot extensions the model can read. */
            accepted_extensions: string[];
            /**
             * Format: int64
             * @description The largest single upload request; send a larger file in chunks of at most this size.
             */
            chunk_bytes: number;
            /** @description True when the server downscales a larger image in one of `inline_image_formats` to fit `inline_image_max_bytes`, so a client need not. */
            inline_image_downscale: boolean;
            /** @description Extensions handed to the model as images. */
            inline_image_formats: string[];
            /**
             * Format: int64
             * @description The largest image (raw bytes) handed to the model as an image.
             */
            inline_image_max_bytes: number;
            /**
             * Format: int64
             * @description The largest document whose text is extracted for the model; a larger one is stored but not read.
             */
            max_extract_bytes: number;
            /**
             * Format: int64
             * @description One non-image file (ARTIFACT_ATTACHMENT_MAX_FILE_MB).
             */
            max_file_bytes: number;
            /** @description Files one message carries in the composer. */
            max_files: number;
            /**
             * Format: int64
             * @description One image (ARTIFACT_ATTACHMENT_MAX_IMAGE_MB).
             */
            max_image_bytes: number;
            /**
             * Format: int64
             * @description One upload, all chunks of one file (ARTIFACT_ATTACHMENT_MAX_TOTAL_MB).
             */
            max_total_bytes: number;
        };
        /** @description What happened before the error, never what was said. A breadcrumb of another type is dropped. NOTE(W2): internal/api/v2/telemetry/report.go:68. */
        ClientErrorBreadcrumb: {
            /** @description When, as an ISO 8601 time. */
            at?: string;
            /** @description A stable error code. */
            code?: string;
            /** @description GET, HEAD, POST, PUT, PATCH, DELETE or OPTIONS. */
            method?: string;
            /** @description A navigation's page route template, or a request's API route template (kept only when it is one of the server's routes). */
            route?: string;
            status?: number;
            /** @description navigation, request, lifecycle or error. */
            type: string;
        };
        /** @description A client error report (ADR-0058 decision 12): no conversation content, no path below the home directory, no screenshot. Members outside this shape are ignored. Every bound is in UTF-8 bytes, not characters (the client cuts to it at a character boundary); a field over its bound is dropped, and a dropped required field is kept as `[redacted]`. JSON null is not a string. NOTE(W2): internal/api/v2/telemetry/report.go:52. */
        ClientErrorReport: {
            /** @description At most 64 bytes; may be empty. */
            app_version: string;
            breadcrumbs?: components["schemas"]["ClientErrorBreadcrumb"][];
            /** @description At most 128 bytes. */
            error_class: string;
            /** @description The level the client reports at, errors or errors_and_performance; absent reads as errors. Another value is 400, a level above the policy's is 403. */
            level?: string;
            /** @description The error message after the client's scrubbing, at most 1 KiB (1024 bytes); may be empty. */
            message: string;
            /** @description At most 64 bytes. */
            os_version?: string;
            /** @description The client platform (web, macos, windows, linux, ios, android), lower case. */
            platform: string;
            /** @description The route template of the page (`/chat/:conversationId`), never a full URL, at most 256 bytes; a value that is not template-shaped is dropped. */
            route?: string;
            /** @description The stack, symbolicated where possible, at most 8 KiB (8192 bytes). */
            stack?: string;
            /** @description The support reference of the failed call, 32 lower-case hex characters. */
            support_reference?: string;
        };
        /** @description NOTE(W2) internal/api/v2/telemetry/handler.go:150. */
        ClientErrorReportAccepted: {
            accepted: boolean;
            /** @description How many fields the server's checks dropped. */
            dropped_fields: number;
        };
        /** @description The public subset of the native client policy (ADR-0025 decision 5); the full policy travels with every token response. NOTE(W2): internal/api/v2/discovery/document.go:100 (`PublicPolicy`). */
        ClientPublicPolicy: {
            /** @description Client contract 1.3. Dictation may use a recogniser that sends audio off the device (the platform's server recogniser or the workspace's transcription model). False means on-device recognition only. Default false. */
            allow_cloud_stt: boolean;
            /** @description Client contract 1.3. A notification may offer actions (mark read, open an approval). A decision always needs the app unlocked. Default true. */
            allow_notification_actions: boolean;
            /** @description Client contract 1.3. The system share sheet may send text, links, files and photos into the app. Default true. */
            allow_share_in: boolean;
            /** @description Client contract 1.3. Copy, share and export of messages and transcripts out of the app are allowed. Default true. */
            allow_share_out: boolean;
            /** @description Client contract 1.3. Widgets, home-screen quick actions and other surfaces outside the app may show conversation and agent titles. False means counts only. Default false. */
            allow_system_surfaces: boolean;
            client_telemetry?: components["schemas"]["ClientPublicTelemetry"];
            /** @description Client contract 1.5 (ADR-0029 decision 6). The token policy's `local_work.allowed`: a desktop app may offer local work. The rest of the `local_work` group travels only with a token. Default false. */
            local_work_allowed: boolean;
            /** @description Deployment-wide minimum client version; empty means none. The document's per-client `min_client_version` entry, when present, is never lower than this. */
            min_client_version: string;
            /** @description Client contract 1.3. What a notification shows on the lock screen: `none` (a generic text only, the default) or `title` (the conversation or item title). Message content is never shown. Treat an unknown value as `none`. */
            notification_preview: string;
            /** @description Offline storage is allowed. */
            offline_enabled: boolean;
            /** @description The client must refuse to run without a device passcode or biometric lock. */
            require_device_lock: boolean;
            /** @description Client contract 1.45 (ADR-0052 decision 7). The IT support line the apps show in About and Settings, one line of text (an email address, a phone number or an https address among it is a link); empty means none. A device's managed `support_contact` wins over it. A server before 1.45 sends none. */
            support_contact?: string;
        };
        /** @description Client contract 1.79 (ADR-0058 §12). The client telemetry policy of the two native kinds, so an app can show its consent screen before sign-in. The discovery document is anonymous and cached, so it cannot name the caller's own kind: a signed-in app reads its own entry from the token response's `client_policy.client_telemetry`, and the web application from the platform settings. A saved change reaches this document within its existing cache lifetime. Only the two enums per kind; nothing else is ever added here. A server before 1.79 sends none. */
        ClientPublicTelemetry: {
            desktop: components["schemas"]["ClientTelemetry"];
            mobile: components["schemas"]["ClientTelemetry"];
        };
        /** @description Client contract 1.79 (ADR-0058 §12). One client kind's telemetry policy, the `client_telemetry` admin Configuration section. `policy`: `forbidden` (send nothing, hide the control with its reason), `default_off` (off until the person turns it on), `default_on` (on at `level` until the person turns it off) or `required` (on at `level`; the person cannot turn it off). `level` is what a policy that turns reporting on uses: `errors` or `errors_and_performance` (accepted, but no performance payload is defined yet, so clients send errors only). A managed device's level (MDM) applies under the same rules. Treat an unknown policy as `forbidden` and an unknown level as `errors`. NOTE(W2): internal/platformconfig/clienttelemetry.go (`ClientTelemetry`). */
        ClientTelemetry: {
            /** @enum {string} */
            level: "errors" | "errors_and_performance";
            /** @enum {string} */
            policy: "forbidden" | "default_off" | "default_on" | "required";
        };
        /** @description A refusal of the client telemetry route. NOTE(W2): internal/api/v2/telemetry/handler.go:163. */
        ClientTelemetryError: {
            /** @description telemetry_forbidden, telemetry_level_not_allowed, telemetry_invalid_report, telemetry_report_too_large, telemetry_rate_limited or invalid_client_version. */
            error: string;
            error_description?: string;
        };
        /** @description The 426 answer to a native client whose `X-Client-Version` is below the minimum (ADR-0025 decision 5). Only callers authenticated by a native access token, and the native token endpoint, are judged. NOTE(W2): internal/api/middleware/client_version.go:176 (`WriteClientUpgradeRequired`). */
        ClientUpgradeRequiredError: {
            /** @description Always client_upgrade_required. */
            error: string;
            error_description?: string;
            /** @description The minimum this client must update to. */
            min_client_version: string;
        };
        /** @description NOTE(W2): internal/api/v2/configurations/handler.go, ListResponse (compat) and dto.go, CurrentConfigurationListDTO (reviewed). */
        ConfigurationListResponse: {
            items: components["schemas"]["ConfigurationRow"][];
            limit: number;
            offset: number;
            /** @description Present only when `include_shared=true`. `compat` emits an empty block rather than omitting the key. */
            shared?: components["schemas"]["ConfigurationSharedPage"];
            /** @description Rows that match the filter, not rows in this page. It is counted before the page is read, so it survives a page that comes back short. */
            total: number;
        };
        /** @description NOTE(W2): the union of internal/api/v2/configurations/handler.go's Model (compat) and internal/application/configurations/models.go's CurrentModelCatalogItem (reviewed). */
        ConfigurationModelItem: {
            /** @description `reviewed` only, and section=llm only. What the gateway charges per 1M cached input tokens, in USD; it applies no cache discount today, so it equals the input price. Absent or null when unknown or when the caller may not see amounts (the budget routes' can_see_amounts rule). */
            cached_input_cost_per_1m_tokens?: number | null;
            /**
             * Format: uuid
             * @description `compat` only. A copy of `id`.
             */
            config_id?: string;
            /** @description `compat` only. A copy of `name`. */
            config_name?: string;
            /** @description `reviewed` only. */
            context_window?: number | null;
            /** @description `reviewed` only. The currency of the three cost fields, always "USD". Present exactly when they are. */
            currency?: string | null;
            data?: {
                [key: string]: unknown;
            };
            /** @description `reviewed` only. The project default. */
            default?: boolean;
            /** @description `reviewed` only, and llm_model only. The optional one-line text an admin writes on the model (at most 40 characters). Pickers show it under the model name. It is display text and never reaches the provider. Absent when the model has none. `compat` carries the same value inside `data`. */
            description?: string | null;
            /** @description `reviewed` only. */
            display_name?: string | null;
            /**
             * @description `reviewed` only, and section=llm only (client contract 1.142, issue 4291). The `id` that `GET /llm/v1/models` lists for this model: the configuration's `elitea_title`, or `name` when the title is empty. It is exact text: letter case and spaces are kept. Absent when the gateway serves another model, or none, for that id, for example when the project's own model has the same id. Join the two lists on this field, not on `name`: two models can have the same `name`.
             * @example Claude Haiku 5.5
             */
            gateway_model_id?: string;
            /** @description `reviewed` only. */
            high_tier?: boolean | null;
            /**
             * Format: uuid
             * @description `compat` only, and it is the id of the CONFIGURATION, not of a model. `reviewed` emits no id at all, and the shipped client synthesises one from `project_id` and `name`.
             */
            id?: string;
            /** @description `reviewed` only, and section=llm only. USD per 1M input tokens from the gateway's price catalogue (gateway.gateway_models, the table the budget gate prices with). Absent or null when the price is unknown or when the caller may not see amounts (the budget routes' can_see_amounts rule: the caller's personal project, or the project admin role). */
            input_cost_per_1m_tokens?: number | null;
            /** @description `compat` only, and it is ALWAYS false: that handler does not read the project default. Read `default_model_name` on the envelope instead. */
            is_default?: boolean;
            /** @description `reviewed` only. */
            low_tier?: boolean | null;
            /** @description Optional provider input-only ceiling, inside the combined context window. */
            max_input_tokens?: number | null;
            /** @description `reviewed` only. */
            max_output_tokens?: number | null;
            /** @description BOTH. The model name a caller selects. */
            name: string;
            /** @description `reviewed` only. */
            openai_compatible?: boolean | null;
            /** @description `reviewed` only, and section=llm only. USD per 1M output tokens from the gateway's price catalogue. Absent or null when unknown or when the caller may not see amounts (the budget routes' can_see_amounts rule). */
            output_cost_per_1m_tokens?: number | null;
            /**
             * Format: uuid
             * @description BOTH.
             */
            project_id: string;
            /**
             * @description `reviewed` only, and section=llm only (ADR-0038 decision 3). How the runtime controls the model's thinking: effort sends reasoning_effort, budget sends a thinking budget or adaptive thinking, toggle sends chat_template_kwargs.enable_thinking, fixed_on and fixed_off send nothing. The model's own data.reasoning_control wins; else the first family default of elitea_runtime.model_reasoning_defaults that matches the name, for a model with supports_reasoning true (shared migration 0225). ABSENT when neither declares a form: the runtime then keeps its previous form.
             * @example toggle
             * @enum {string}
             */
            reasoning_control?: "effort" | "budget" | "toggle" | "fixed_on" | "fixed_off";
            /**
             * @description `reviewed` only, and section=llm only. True: on a request that carries tools, reasoning_effort auto (or no setting) sends thinking off on every step, planning included; a request without tools still thinks, and an explicit level is sent as chosen (the GPT-5.6 family default). Resolved like reasoning_control. ABSENT when undeclared.
             * @example false
             */
            reasoning_off_with_tools?: boolean;
            /**
             * @description `reviewed` only, and section=llm only. True: reasoning_effort auto keeps thinking on routine tool steps. Resolved like reasoning_control. ABSENT when undeclared.
             * @example false
             */
            reasoning_tool_steps?: boolean;
            /** @description `compat` only. */
            section?: string;
            /** @description `reviewed` only (client contract 2.6, issue 4905). Present when another model has the same name and the gateway uses that one, never this one. It names the model that is used. Absent when this model is used, when the gateway does not say (for example an older gateway), and when the model that is used is not in this list. */
            shadowed_by?: {
                /** @description The name of the model that is used (the same text as `name`). */
                name: string;
                /** @description True when the model that is used belongs to the platform's public project, not to the project asked about. */
                shared: boolean;
            };
            /** @description `reviewed` only. */
            shared?: boolean;
            /** @description `reviewed` only. */
            supports_reasoning?: boolean | null;
            /** @description `reviewed` only. */
            supports_vision?: boolean | null;
            /**
             * @description "Tools in requests" of the model (ADR-0073), `section=llm` only. `automatic`, the default and what an absent value means: the platform sends a short index of the tools when their definitions are large for the model. `send_all`: every definition is sent in each request to this model, for every agent that uses it, and "Keep ready" has no effect. It holds from the next run. It is written as `data.tools_in_requests` of the model's configuration row, by the routes that write a model.
             * @enum {string}
             */
            tools_in_requests?: "automatic" | "send_all";
            /** @description `compat` only. One of llm_model, embedding_model, asr_model, tts_model, image_generation_model. */
            type?: string;
        };
        /** @description NOTE(W2): internal/api/v2/configurations/handler.go, ListModels (compat) and internal/application/configurations/models.go, CurrentModelCatalog (reviewed). */
        ConfigurationModelListResponse: {
            /** @description `reviewed` only. True when `default_model_name` is the default an admin configured for the project or the platform. False when no configured default is in the catalogue and `default_model_name` is only the first item. Omitted when false. */
            default_model_configured?: boolean;
            /** @description `reviewed` only. `compat` emits neither this key nor the one below, and its `is_default` is always false, so a client reading a default model from a compat deployment gets nothing rather than a wrong answer. */
            default_model_name?: string | null;
            /**
             * Format: uuid
             * @description `reviewed` only.
             */
            default_model_project_id?: string | null;
            /** @description `reviewed` only, and omitted when unset. */
            high_tier_default_model_name?: string | null;
            /**
             * Format: uuid
             * @description `reviewed` only, and omitted when unset.
             */
            high_tier_default_model_project_id?: string | null;
            items: components["schemas"]["ConfigurationModelItem"][];
            /** @description `reviewed` only, and omitted when unset. */
            low_tier_default_model_name?: string | null;
            /**
             * Format: uuid
             * @description `reviewed` only, and omitted when unset.
             */
            low_tier_default_model_project_id?: string | null;
            total: number;
        };
        /** @description NOTE(W2): the union of internal/api/v2/configurations/handler.go's Configuration (compat) and internal/api/v2/configurations/dto.go's CurrentConfigurationDTO (reviewed). */
        ConfigurationRow: {
            /**
             * Format: uuid
             * @description BOTH.
             */
            author_id?: string | null;
            /** @description BOTH. */
            created_at: string;
            data?: {
                [key: string]: unknown;
            };
            /** @description BOTH. The row's stored title, and the name every reader resolves a credential by: a toolkit stores the reference `{"github_configuration": {"elitea_title": …}}`, and the credential picker builds its options from this field. `compat` served the column as `name` alone until the two were aligned, so against that handler the picker offered nothing to link. */
            elitea_title?: string;
            /**
             * Format: uuid
             * @description The configuration's id. BOTH handlers emit it.
             */
            id?: string;
            /** @description `reviewed` only. */
            is_pinned?: boolean;
            /** @description BOTH. `compat` omits the key when the column is empty; `reviewed` emits null. */
            label?: string | null;
            meta?: {
                [key: string]: unknown;
            };
            /** @description `compat` only, and the same column it also serves as `elitea_title`. Kept for the clients that already read it. */
            name?: string;
            options?: {
                [key: string]: unknown;
            };
            /**
             * Format: uuid
             * @description BOTH.
             */
            project_id: string;
            /** @description The catalogue section the type belongs to. The list is filtered on it, one request per section. */
            section: string;
            /** @description BOTH. True when the row is published to the public project. */
            shared: boolean;
            /** @description BOTH. Which writer created the row. */
            source: string;
            /** @description BOTH. Why `status_ok` is what it is. */
            status_logs?: string | null;
            /** @description BOTH. The admission verdict for the row. It is NOT a live connection check. */
            status_ok: boolean;
            /** @description The credential type, for example `sharepoint`. */
            type: string;
            /** @description BOTH. */
            updated_at?: string | null;
        };
        /** @description NOTE(W2): the `shared` block, read from the PUBLIC project's schema. `compat` always emits the block and leaves it empty when no public project is configured; `reviewed` omits the key instead. */
        ConfigurationSharedPage: {
            items: components["schemas"]["ConfigurationRow"][];
            limit?: number;
            offset?: number;
            total: number;
        };
        /** @description Client contract 1.12. The activity status of a conversation. A turn transition (a start, a pause, a finish, a failure or a cancel) re-delivers the list row in the `changes_since` delta; a streamed token does not. The project event stream (`conversation_activity` events) also sends each transition to the members who can see the conversation. */
        ConversationActivity: {
            /**
             * Format: date-time
             * @description When the conversation entered `state`, in UTC.
             */
            since: string;
            /** @description `running` (a turn of the conversation is in flight), `needs_you` (the newest message waits for the user: a tool approval, an answer to a question, an authorization or other input) or `idle` (anything else). A client shows an unknown value as `idle`. */
            state: string;
        };
        /** @description Client contract 1.10. The member who archived the conversation. Present on a list row only when `is_archived` is true. `name` is the user's display name, or an empty string when the server cannot resolve one. */
        ConversationArchivedBy: {
            /**
             * Format: uuid
             * @description The user id.
             */
            id: string;
            name: string;
        };
        /** @description A chunk of a chunked upload was stored; the file is assembled when the last chunk arrives, and that request answers 201. NOTE(W2): internal/api/v2/conversations/attachments.go:425. */
        ConversationAttachmentChunkReceived: {
            chunk_index: number;
            file_id: string;
            message: string;
            /** @description Always `chunk_received`. */
            status: string;
            total_chunks: number;
        };
        /** @description One stored file. Send `filepath` back verbatim in the chat send's `payload.attachments`. NOTE(W2): internal/api/v2/conversations/attachments.go:234 (`attachmentCreated`). */
        ConversationAttachmentUploaded: {
            /** Format: int64 */
            file_size: number;
            /** @description `/{bucket}/{conversation_uuid}/{file name}`. The file name is the uploaded one, numbered (`name (1).ext`) when the conversation already holds that name (client contract 1.13). */
            filepath: string;
        };
        /** @description NOTE(W2): read key by key from a free JSON body by internal/api/v2/conversations/handler.go:653 (`Create`). Unknown keys are ignored. */
        ConversationCreateRequest: {
            /**
             * Format: uuid
             * @description Optional idempotency key (issue 3077): the sending message's client id, a UUID generated once per message and sent again on every retry. A create whose id already made a conversation of the caller in this project answers that conversation (201, with its participants) and makes no second one. Kept as `meta.client_request_id`; a `meta.client_request_id` in the body is ignored. A value that is not a UUID is a 400.
             */
            client_request_id?: string;
            instructions?: string;
            /** @description Defaults to private when absent. A non-boolean value is a 400. */
            is_private?: boolean;
            meta?: {
                [key: string]: unknown;
            };
            /** @description Limit: at most 128 characters (issue 1968). Not declared as `maxLength` because the `client` subset is additive-only (ADR-0025 decision 6); the server answers 400 with `field` and `max_length`. */
            name?: string;
            /** @description Participants to add at creation. Each needs `entity_name` and `entity_meta`; `entity_meta.project_id` defaults to this project. */
            participants?: components["schemas"]["ConversationParticipant"][];
            /** @description The conversation's origin (`chat` by default; `deepwiki` and similar for hidden ones). */
            source?: string;
        };
        /** @description One conversation with its participants, and with its newest message groups when `messages_limit` is set. NOTE(W2): internal/api/v2/conversations/handler.go:581 (`Get`); the map is built at :604-628. */
        ConversationDetail: {
            /** Format: date-time */
            created_at: string;
            /** Format: uuid */
            created_by: string;
            description?: string;
            editor_test_runs?: components["schemas"]["EditorTestRunsPage"];
            /**
             * Format: uuid
             * @description Null when the conversation sits outside every folder.
             */
            folder_id?: string | null;
            forked_from?: components["schemas"]["ConversationForkedFrom"];
            /** Format: uuid */
            id: string;
            instructions?: string;
            /** @description Always present; a row that cannot say reads as private. */
            is_private: boolean;
            message_count: number;
            /** @description Present only when `messages_limit` > 0. The legacy message-group projection (items and their details). Prefer the message list (listConversationMessages) for a transcript: it is the read that supports `changes_since`. Each group carries `role` (`user` or `assistant`, from its author's participant row, as the message list's `role` is): a fork copies another member's questions without making that member a participant of the fork, so the participant list alone cannot tell such a question from an answer. */
            message_groups?: {
                [key: string]: unknown;
            }[];
            meta: {
                editor_test?: components["schemas"]["EditorTestContext"];
                is_hidden?: boolean;
            } & {
                [key: string]: unknown;
            };
            name: string;
            participants: components["schemas"]["ConversationParticipant"][];
            /** Format: uuid */
            project_id: string;
            source?: string;
            /** Format: date-time */
            updated_at: string;
            /** @description Who runs the thread's turns now (ADR-0034): `local` (also when the thread was never sent), `cloud` (the cloud executor owns a handed-off Local work thread) or `returning` (a take back is under way). */
            workspace_executor?: string;
        };
        /** @description The `format=json` body. The Markdown document is rendered from this same model, so the two formats cannot describe different conversations. */
        ConversationExport: {
            /** Format: date-time */
            created_at: string;
            description?: string;
            /**
             * Format: date-time
             * @description When this document was produced, in UTC.
             */
            exported_at: string;
            /** Format: uuid */
            id: string;
            /** @description The number of messages in `messages`, which is the whole transcript. */
            message_count: number;
            messages: components["schemas"]["ConversationExportMessage"][];
            name: string;
            /** Format: uuid */
            project_id: string;
            /** Format: date-time */
            updated_at: string;
        };
        ConversationExportMessage: {
            /** @description The display name of the participant that wrote the message, when the participant list resolves one. Absent for a message whose author cannot be named; the Markdown document then falls back to the role. */
            author?: string;
            content: string;
            content_type?: string;
            /** Format: date-time */
            created_at: string;
            /** Format: uuid */
            id: string;
            metadata?: {
                [key: string]: unknown;
            };
            /** @description `user` or `assistant` as the transcript stored it. Passed through rather than normalised, so an export records what was written. */
            role: string;
        };
        /** @description Client contract 1.11. The conversation this conversation was forked from (forkConversation), and the fork point. Absent when the conversation is not a fork. The source can be deleted, or become invisible to the reader, later; then the ids stay and `name` is absent. */
        ConversationForkedFrom: {
            /** @description getConversation of a rewind only. What the abandoned turns after the fork point tried, in the runtime's shared v1 context summary record (`version` 1, at most 32 KiB): the request's `branch_summary`, or one the server built from those turns' text. */
            branch_summary?: {
                /** @description Always 1. */
                version: number;
            } & {
                [key: string]: unknown;
            };
            /**
             * Format: uuid
             * @description The source conversation's id.
             */
            conversation_id: string;
            /**
             * Format: uuid
             * @description The id of this conversation's copy of the fork point message group, when there is one: the turns up to it are the copied history. A desktop places a rewind's branch summary after it when it rebuilds its session from the server.
             */
            cut_message_uuid?: string;
            /**
             * Format: uuid
             * @description The id of the fork point message group. Absent when the whole conversation was forked.
             */
            message_id?: string;
            /** @description `fork` or `rewind` (forkConversation's `mode`). A fork made before rewinds existed reads `fork`. A client lists the source of a rewind under it as the earlier attempt. */
            mode?: string;
            /** @description getConversation only. The source conversation's current name. Present only when the source still exists and the reader can see it; a client shows the "Forked from" link only then. */
            name?: string;
        };
        /** @description The legacy page carries `total` and `rows` only. With `changes_since` (ADR-0025 WP6) the same two keys keep their meaning — the rows are the legacy row shape, oldest change first, and `total` is the size of the caller's whole filtered list now — and `tombstones`, `next_cursor` and `has_more` are added. */
        ConversationListing: {
            /** @description Delta mode only. True when this page was cut short by `limit`; call again with `next_cursor` straight away. */
            has_more?: boolean;
            /** @description Delta mode only. The opaque cursor for the next call. It never moves past the database clock minus a 5 s settle window, so rows changed within that window come back again; upsert by id. */
            next_cursor?: string;
            rows: components["schemas"]["ConversationSummary"][];
            /** @description Delta mode only. Conversations deleted (`deleted`) or gone from this list for this caller (`access_lost`: made private, the caller removed as a participant, or no longer matching the list filter) since the cursor. A private conversation's deletion is told only to its author, its former user participants and project admins. */
            tombstones?: components["schemas"]["SyncTombstone"][];
            total: number;
        };
        /** @description One message group of a transcript. NOTE(W2): internal/api/v2/conversations/handler.go:74 (`Message`). Delta rows (`changes_since`) use the same projection, byte for byte. */
        ConversationMessage: {
            /** @description Client contract 1.38: the participant ids the message is for. Empty is everyone. The frames of the run that writes an answer carry the same list. */
            addressed_to?: string[];
            /**
             * @description Client contract 1.38: the author participant's kind when the message was written. A message an attachment wrote (a toolkit answer) is `agent`.
             * @enum {string}
             */
            author_kind?: "human" | "agent" | "ephemeral_agent" | "system";
            /** Format: uuid */
            author_participant_id?: string;
            /**
             * @description Client contract 1.38: what started the message. Absent when unknown.
             * @enum {string}
             */
            cause?: "human_message" | "agent_mention" | "heartbeat" | "delegation" | "system";
            content: string;
            content_type?: string;
            /** Format: uuid */
            conversation_id: string;
            /** Format: date-time */
            created_at: string;
            /**
             * Format: uuid
             * @description The message group's id. For an assistant answer this is the `response_message_id` the send returned. A tombstone carries it as `id`.
             */
            id: string;
            /** @description Present (true) only while the turn is in flight. */
            is_streaming?: boolean;
            /** @description Omitted, not empty, for a group with no attachments. */
            message_items?: components["schemas"]["AttachmentMessageItem"][];
            metadata?: {
                /** @description Client contract 1.60 (ADR-0044 Amendment 1). On an answer whose agent had a delegation refused or narrowed: one notice per call, as its `delegation_refused` and `delegation_narrowed` frames left them, with `can_review` and `editors` derived for the viewer. Show each at the callee's tool-call row (`id` is its `tool_run_id`). Absent when none. */
                delegation_notices_v1?: components["schemas"]["DelegationNotice"][];
                grounding?: components["schemas"]["GroundingIndicator"];
                /** @description On an answer: the skills the run applied, each once. Client contract 1.121 (ADR-0050 amendment 3, decision 7) adds the skills the model loaded from the skill catalogue, marked `loaded_by_model` with the skill version it read. Absent when the run applied none. */
                invoked_skills?: components["schemas"]["MessageInvokedSkill"][];
                /** @description Client contract 1.14. On a user's message: the user ids the sender tagged (the send's `user_ids`), deduplicated, in the order sent, at most 64. Absent when the message tags nobody and on messages sent before 1.14. These are who was TAGGED, not who was notified: notification only reaches project members other than the sender. */
                mentioned_user_ids?: string[];
                /** @description Client contract 1.14. On a user's message: true when it tagged `@everyone` (the send's `sending_to_everyone`); absent otherwise. */
                mentions_everyone?: boolean;
                /** @description Client contract 1.48 (ADR-0050 decision 4). On a cloud answer whose agent started temporary sub-agents (`spawn_agent`): one lane per child, as its `agent_subagent` frames left it. Show each under the `spawn_agent` tool row whose call id is its `parent_call_id`, with its display name and a "temporary" badge. Absent when the answer started none. */
                subagents_v1?: components["schemas"]["SubAgentLane"][];
            } & {
                [key: string]: unknown;
            };
            /** Format: uuid */
            reply_to_id?: string;
            /** @description `user` or `assistant`. */
            role: string;
            /**
             * Format: uuid
             * @description Deprecated in client contract 1.38: read `addressed_to`. Kept for one release; it is the single addressee when there is one.
             */
            sent_to_id?: string;
            /** @description The in-flight turn's execution id; present only with `is_streaming`. */
            task_id?: string;
            /**
             * Format: date-time
             * @description When the group was last rewritten (an answer finalised or regenerated). Omitted when never.
             */
            updated_at?: string;
            /**
             * @description Client contract 1.38: `side` is agent-to-agent talk, shown collapsed.
             * @enum {string}
             */
            visibility?: "all" | "side";
        };
        /** @description The transcript page. Legacy mode carries `items`, `total`, `page`, `page_size` and `total_pages` (NOTE(W2): internal/api/v2/conversations/handler.go:148). With `changes_since` (ADR-0025 WP6) it carries `items` (changed groups, oldest change first), `total` (groups in the conversation now), `tombstones`, `next_cursor` and `has_more` (internal/api/v2/conversations/changes.go, `MessageChanges`). */
        ConversationMessageListing: {
            /** @description Delta mode only. See ConversationListing.has_more. */
            has_more?: boolean;
            items: components["schemas"]["ConversationMessage"][];
            /** @description Delta mode only. See ConversationListing.next_cursor. */
            next_cursor?: string;
            page?: number;
            page_size?: number;
            /** @description Delta mode only. Message groups deleted since the cursor (`id` is the group id). */
            tombstones?: components["schemas"]["SyncTombstone"][];
            total: number;
            total_pages?: number;
        };
        /** @description One participant of a conversation (a user, an agent or pipeline, a toolkit, a model). NOTE(W2): internal/api/v2/conversations/handler.go:240 (`Participant`). */
        ConversationParticipant: {
            /** @description The stable keys are typed below; every other key is the kind's own. For a `user` participant `id` is the USER id — the value a chat send's `user_ids` mention list carries — never the participant row id. */
            entity_meta?: ({
                /**
                 * Format: uuid
                 * @description The GUID of a user, an application, a pipeline or a toolkit; `entity_name` says which. Absent for `llm` and `dummy`.
                 */
                id?: string;
                /** @description An `llm` participant's model. */
                model_name?: string;
                /**
                 * Format: uuid
                 * @description The project that owns an application, pipeline or toolkit.
                 */
                project_id?: string;
            } & {
                [key: string]: unknown;
            }) | null;
            /** @description `user`, `application`, `toolkit`, `llm` and similar; read it, do not enumerate it. */
            entity_name: string;
            entity_settings?: ({
                /** @description One of since_joined or full (no enum: the values collide with generated constants). ADR-0050 decision 9b: `since_joined` is "share history from: now" when an agent is added; the agent sees only what was said after it joined, plus its own answers. Absent or `full` is the version's own `meta.context.history`. It only narrows a version that sees everything. Any other value is refused 422. */
                context_history?: string | null;
                /**
                 * Format: uuid
                 * @description The application or pipeline version a chat send to this participant runs.
                 */
                version_id?: string;
            } & {
                [key: string]: unknown;
            }) | null;
            /** Format: uuid */
            id: string;
            /**
             * @description Client contract 1.38: what the participant is. Absent for an attachment (a toolkit, a prompt), which is in the conversation but never speaks. Read it instead of inferring from `entity_name`.
             * @enum {string}
             */
            kind?: "human" | "agent" | "ephemeral_agent" | "system";
            meta?: ({
                /** @description Every other kind's display name. */
                name?: string;
                /** @description A `user` participant's display name. */
                user_name?: string;
            } & {
                [key: string]: unknown;
            }) | null;
            persona?: components["schemas"]["ConversationParticipantPersona"];
        };
        /** @description One participant to add (see `addConversationParticipants` for the keys each kind needs). NOTE(W2): internal/api/v2/conversations/participant_settings.go:131 (`Participant.Validate`). */
        ConversationParticipantCreate: {
            entity_meta: {
                /**
                 * Format: uuid
                 * @description The GUID of a user, an application, a pipeline or a toolkit; `entity_name` says which.
                 */
                id?: string;
                /** @description An `llm` participant's model. */
                model_name?: string;
                /** @description The display name of an application, pipeline or toolkit. */
                name?: string;
                /**
                 * Format: uuid
                 * @description The owning project of an application, pipeline or toolkit; defaults to the path project.
                 */
                project_id?: string;
                /** @description A user's display name. */
                user_name?: string;
            } & {
                [key: string]: unknown;
            };
            /** @description `user`, `application`, `pipeline`, `toolkit`, `llm` or `dummy`. */
            entity_name: string;
            entity_settings?: {
                /** @description One of since_joined or full (no enum: the values collide with generated constants). ADR-0050 decision 9b: `since_joined` is "share history from: now" when an agent is added; the agent sees only what was said after it joined, plus its own answers. Absent or `full` is the version's own `meta.context.history`. It only narrows a version that sees everything. Any other value is refused 422. */
                context_history?: string | null;
                /**
                 * Format: uuid
                 * @description The application or pipeline version to run.
                 */
                version_id?: string;
            } & {
                [key: string]: unknown;
            };
        };
        /** @description Client contract 1.38: the agent's persona in this conversation, from the soul of the version the conversation runs, refreshed on every turn. Absent when the agent has none. Show `display_name` instead of the agent's name when it is set. */
        ConversationParticipantPersona: {
            /**
             * @deprecated
             * @description Deprecated by client contract 1.49: read `avatar_pack_v1`. Reserved by contract 1.38 as a string. Servers 1.46 to 1.48 sent the avatar pack OBJECT here, against its declared type, so a strict codegen client could reject the whole participant (issue 1881). From 1.49 the server never sends this property. A client that still talks to a 1.46 to 1.48 server may read it as unknown JSON and validate it (`avatarPackOf` in `@elitea/client-core/conversation`). A create request does not set it.
             */
            avatar_pack?: string;
            /** @description Client contract 1.49 (ADR-0050 decision 6, issue 1881): on a read, the avatar pack of the version the agent participant runs, read live from the version on every participants read; absent when the version has none (the client then shows `entity_settings.icon_meta`). Only a participant of the conversation's own project, bound to a version of its own agent, carries it. A client still validates it (`avatarPackOf`) and ignores a value that is not a valid pack. A create request does not set it. */
            avatar_pack_v1?: components["schemas"]["AgentAvatarPackV1"];
            display_name?: string;
            pronouns?: string;
            role?: string;
        };
        /** @description Client contract 1.12. The caller's read marker of a conversation after markConversationRead. */
        ConversationReadState: {
            /**
             * Format: uuid
             * @description The conversation's id.
             */
            conversation_id: string;
            /**
             * Format: uuid
             * @description The id of the message group the marker points to. Absent when the conversation has no message.
             */
            last_read_message_id?: string;
            /**
             * Format: date-time
             * @description The read marker, in UTC. It never moves back: a read of an older message keeps the newer marker.
             */
            read_at: string;
            /** @description The row's `unread` for the caller after the read. It is true when the caller read up to a message that is older than the newest answer. */
            unread: boolean;
        };
        /** @description The skills pinned to a conversation, oldest first. */
        ConversationSkillList: {
            /** @description How many skills a conversation may hold (five pins). A message may name five more with `~name` or a pick; pinned skills do not count toward those five. */
            max: number;
            /** @description Client contract 1.121 (ADR-0050 amendment 3, decision 3). The conversation's "Let the model use project skills": true unless the conversation turned it off. Off means pins and picks only, for every agent and model of the conversation, the Orchestrator included. Changed with updateConversationSkillSettings. */
            model_skills: boolean;
            rows: components["schemas"]["ConversationSkillPin"][];
            total: number;
        };
        /** @description One skill pinned to a conversation. It carries no skill text. */
        ConversationSkillPin: {
            /** @description False when the pin is not applied for the caller: a project skill they cannot read, or a listing version that is yanked, withdrawn or delisted. A turn skips such a pin for that caller, and the client says so. */
            available: boolean;
            description: string;
            /** Format: uuid */
            id: string;
            /** @description `project` (a project skill) or `listing` (a Marketplace skill listing version, pinned by reference). */
            kind: string;
            /**
             * Format: uuid
             * @description The listing, for kind `listing`.
             */
            listing_id?: string;
            /**
             * Format: uuid
             * @description The pinned version of the listing, for kind `listing`.
             */
            listing_version_id?: string;
            /** @description The skill's name; for a listing, the listing's. Empty when the listing is gone, so the pin can still be removed. */
            name: string;
            /** Format: date-time */
            pinned_at: string;
            /**
             * Format: uuid
             * @description The user id of the person who pinned it.
             */
            pinned_by: string;
            /**
             * Format: uuid
             * @description The project skill, for kind `project`.
             */
            skill_id?: string;
            trust: components["schemas"]["ConversationSkillTrust"];
            /** @description The listing version's name, for kind `listing`. */
            version_name?: string;
        };
        /**
         * @description Client contract 1.121 (ADR-0050 amendment 3, decision 3). A conversation's skill setting.
         * @example {
         *       "model_skills": false
         *     }
         */
        ConversationSkillSettings: {
            /** @description "Let the model use project skills". Off means the conversation's turns get their pins and picks only. */
            model_skills: boolean;
        };
        /** @description The state of a pinned skill's text (ADR-0051 amendment 1, A1.6). */
        ConversationSkillTrust: {
            /**
             * Format: uuid
             * @description The project a forked skill came from, when it has one.
             */
            publisher_project_id?: string;
            /** @description `trusted` or `untrusted`. A listing pinned by reference is always `untrusted`. */
            state: string;
        };
        /** @description NOTE(W2): opaque jsonb array round-trip — see items marker. One caveat to the "never inspects" claim: runPublishValidation decodes the column as []string (eliteacore/handler.go:1028-1029), so non-string elements are silently read as an empty list there (spurious "no conversation starters" warning); the store/return round-trip itself is untyped. */
        ConversationStarters: unknown[];
        /** @description One row of listConversations — the run-history panel's (issue #868) light projection of a conversation. `duration` is a placeholder: internal/api/v2/conversations/handler.go's List always answers `-1` for it (no per-conversation duration is computed server-side yet); a caller wanting a displayed duration derives one from created_at/updated_at instead of trusting this field. */
        ConversationSummary: {
            activity?: components["schemas"]["ConversationActivity"];
            /**
             * Format: date-time
             * @description Client contract 1.10. When the conversation was archived, in UTC. Present only when `is_archived` is true.
             */
            archived_at?: string;
            archived_by?: components["schemas"]["ConversationArchivedBy"];
            created_at: string;
            /** @description Always -1 today; see the schema description. */
            duration: number;
            forked_from?: components["schemas"]["ConversationForkedFrom"];
            /** @description Client contract 1.11, forkConversation's answer only. Maps the UUID of each message group the fork copied to the UUID of its copy in the new conversation; empty when nothing was copied. A client that recorded message ids of the source (the desktop's turn history) rewrites them with it. No other read carries it. */
            forked_messages?: {
                [key: string]: string;
            };
            /** @description Whether a message of the conversation carries a file (an upload or an agent-produced file). Only the conversation list rows of the rail carry it (issue 3748); the row menu enables "Export with attachments (.zip)" on it. Absent means false. */
            has_attachments?: boolean;
            /** Format: uuid */
            id: string;
            /** @description Client contract 1.10. The conversation is archived in its project (archiveConversation). The archive is shared by the project, as the pin is: every member who can see the row sees the same value. An archived row keeps its `is_pinned`; a client leaves archived rows out of its pinned section. An archive or unarchive re-delivers the row in the `changes_since` delta of every member who can see it; it does not change `updated_at`. A server before 1.10 omits the field, which means not archived. */
            is_archived: boolean;
            /** @description Client contract 1.4. The conversation is pinned in its project: the project holds a conversation pin for it (pinEntity with entity_type `conversation`, the pin the web app's "Pin on top" sets). A pin is shared by the project, not kept per member, and the row never says who pinned it. A pin or unpin re-delivers the row in the `changes_since` delta; it does not change `updated_at`. A server before 1.4 omits the field, which means not pinned. */
            is_pinned: boolean;
            /**
             * Format: date-time
             * @description Client contract 1.12. The last write of any message of the conversation (a message, the start of a turn, or a change of its state), in UTC. The creation time when the conversation has no message.
             */
            last_activity_at?: string;
            message_groups_count: number;
            /** @description Carries `single_participant` (the entity this conversation was filtered by, when entity_name/entity_meta_id were sent) among other conversation-level flags (`is_hidden`, etc). */
            meta?: {
                [key: string]: unknown;
            } | null;
            name: string;
            /** @description Client contract 1.11. The conversation's origin (`elitea` for a chat, `local_work` for a Local work thread). */
            source?: string;
            /** @description Client contract 1.12. For the CALLER: an answer of the conversation (a message that no user participant wrote, that does not stream, including a pause for the user) changed after the caller's read marker (markConversationRead). A message of a user never makes the conversation unread. The value is personal: two members can see different values on the same row. A server before 1.12 omits the field, which means read. */
            unread?: boolean;
            updated_at: string;
            /** @description Client contract 1.8 (ADR-0034). Who runs the thread's turns now: `local`, `cloud` or `returning`. A handoff transition re-delivers the row in the `changes_since` delta. */
            workspace_executor?: string;
        };
        /** @description A conversation as the create route answers it (201). NOTE(W2): internal/api/v2/conversations/handler.go:32 (`Conversation`), written at :740 (201). */
        CreatedConversation: {
            /** Format: date-time */
            created_at: string;
            /** Format: uuid */
            created_by: string;
            description?: string;
            /** Format: uuid */
            folder_id?: string | null;
            /** Format: uuid */
            id: string;
            instructions?: string;
            is_private?: boolean;
            message_count: number;
            meta?: {
                [key: string]: unknown;
            };
            name: string;
            participants?: components["schemas"]["ConversationParticipant"][];
            /** Format: uuid */
            project_id: string;
            source?: string;
            /** Format: date-time */
            updated_at: string;
        };
        /** @description An agent in the closure of an edge. */
        DelegationClosureNode: {
            /** Format: uuid */
            application_id: string;
            /** @description 0 for the callee itself, then one more per approved grant below it. */
            depth: number;
            items: components["schemas"]["DelegationItem"][];
            name: string;
        };
        /** @description Client contract 1.62. What the callee of a `stale` grant holds now that the grant does not cover: the changes an editor of the caller reviews when they re-approve. Set containment against what the callee held when the grant was proposed, never version equality: a version with the same or a smaller set is not drift. */
        DelegationDrift: {
            added: components["schemas"]["DelegationItem"][];
            /**
             * Format: uuid
             * @description The callee version the changed set was read from; re-approving lists this version's set.
             */
            callee_version_id: string;
            /** @description The SHA-256 of the callee's current set. One notification is sent per edge and digest. */
            digest: string;
        };
        /** @description The 409 of approveDelegationGrant under the governed profile, or the plain error body of any other 409. */
        DelegationGovernedError: {
            /**
             * Format: uuid
             * @description The change request to approve.
             */
            change_request_id?: string;
            /** @description `DELEGATION_GOVERNED` when the grant is approved through its change request. */
            code?: string;
            error: string;
        };
        /** @description The grant of one composition edge (ADR-0044 amendment 1). `items` is what the approver approved; `requested_items` is what the callee held when the grant was proposed; `omitted` is the part of the second that is not in the first. */
        DelegationGrant: {
            /** @description Client contract 1.149. Set for the signed-in person when they may not approve this grant, so a client shows Approve disabled with the reason. `second_approver_required`: they proposed it. Absent when they may. */
            approve_blocked_reason?: string;
            /** Format: date-time */
            approved_at?: string;
            /** Format: uuid */
            approved_by?: string;
            /** Format: uuid */
            callee_application_id: string;
            /**
             * Format: uuid
             * @description The callee version the grant was taken from.
             */
            callee_version_id: string;
            /** Format: uuid */
            caller_application_id: string;
            /**
             * Format: uuid
             * @description The change request that approves a governed grant.
             */
            change_request_id?: string;
            /** @description The state of that change request. */
            change_state?: string;
            /** Format: date-time */
            created_at: string;
            /** @description The SHA-256 of the approved set, as a delegation step records it. */
            digest: string;
            drift?: components["schemas"]["DelegationDrift"];
            /** @description `sub_agent`, `agent_tool`, `pipeline_child` or `pipeline_node`. */
            edge_kind: string;
            /** @description Approved through an ADR-0040 change request, with maker-checker. */
            governed: boolean;
            /** Format: uuid */
            id: string;
            items: components["schemas"]["DelegationItem"][];
            /** @description A pending grant the migration wrote for a composition that existed before grants. */
            legacy: boolean;
            omitted: components["schemas"]["DelegationItem"][];
            /** @description `attach`, `marketplace_hire`, `marketplace_upgrade` or `migration`. */
            origin: string;
            /** Format: uuid */
            proposed_by?: string;
            /** @description The SHA-256 of the set the callee held when the grant was proposed; a different current digest is drift. */
            requested_digest: string;
            requested_items: components["schemas"]["DelegationItem"][];
            /** Format: date-time */
            revoked_at?: string;
            /** Format: uuid */
            revoked_by?: string;
            /** @description Client contract 1.149. True when approving this grant needs a person other than its proposer: the platform setting `require_second_approver` was on when the grant was proposed, or is on now for a grant not yet approved. Always false for a governed grant, whose change request has its own maker-checker. The server refuses the proposer's approval whatever a client shows. */
            second_approver_required?: boolean;
            /** @description `pending` (not approved yet), `approved`, `stale` (the callee now holds more than the grant recorded, see `drift`; the grant still covers what it recorded and the callee runs without the new items), `superseded` (replaced by a re-approval) or `revoked`. */
            state: string;
            /** Format: uuid */
            superseded_by?: string;
            /** Format: date-time */
            updated_at: string;
        };
        DelegationGrantList: {
            grants: components["schemas"]["DelegationGrant"][];
        };
        /** @description One thing a delegation grant lists: a toolkit, a tool of a toolkit, a credential reference, a data class or an egress host. */
        DelegationItem: {
            /** @description `toolkit`, `tool`, `credential`, `data_class` or `egress_host`. */
            kind: string;
            /** @description The toolkit key (`toolkit:<id>`, or `builtin:<type>` for a built-in toolkit), the tool name (`*` when a toolkit that selects every tool is cut to the approved tools), the credential reference id, the data class or the host. */
            name: string;
            /** @description For a tool or a credential, the key of the toolkit it belongs to. */
            toolkit?: string;
        };
        /** @description Client contract 1.60 (ADR-0044 Amendment 1, A1.2 rule 5). A delegation the run refused (`kind: refused`) or narrowed (`kind: narrowed`), shown in the chat at the callee's place: "Agent2 could not use git from Agent1. This delegation is not approved." It carries names and ids only, never a credential value or a tool argument. The model keeps reading the same typed refusal as the tool result. Untrusted text: render it as plain text. */
        DelegationNotice: {
            /** @description Derived for the viewer when the notice is served, never stored: true when the viewer may edit agents in the project and so may open the grant review (Review delegation). Always false for `principal` and `depth`. Absent from a server that cannot say; show the notice without the action. */
            can_review?: boolean;
            /**
             * @description Present on a refusal.
             * @enum {string}
             */
            code?: "DELEGATION_GRANT_MISSING" | "DELEGATION_DEPTH_EXCEEDED";
            depth?: number;
            edge: {
                /** Format: uuid */
                callee_id?: string;
                callee_name: string;
                /**
                 * Format: uuid
                 * @description The calling saved agent; absent when the caller has no saved identity.
                 */
                caller_id?: string;
                caller_name?: string;
                /** @enum {string} */
                kind: "agent_tool" | "pipeline_child" | "sub_agent" | "pipeline_node";
            };
            /** @description When `can_review` is false: the people to ask (the caller's registry owners, else its owner), by display name. */
            editors?: string[];
            /** Format: uuid */
            grant_id?: string;
            /** @description The `tool_run_id` of the call the notice answers; it sits at that row. */
            id: string;
            /** @enum {string} */
            kind: "refused" | "narrowed";
            max_depth?: number;
            /** @description What the callee needs (a refusal) or held beyond its grant (a narrowing). */
            missing: {
                /** @enum {string} */
                kind: "toolkit" | "tool" | "credential" | "data_class" | "egress_host";
                name: string;
                toolkit?: string;
            }[];
            /** @description How many there were when more than `missing` lists. */
            missing_total?: number;
            /**
             * @description `no_grant`: the edge has no approved grant and the run enforces them. `stale`: the callee holds something its approved grant does not cover (drift), so it ran without it ("used without the new toolkit"). `principal`: the person or mandate the run acts for may not use it; an editor cannot fix it, so there is no Review delegation. `depth`: the delegation would pass the maximum depth.
             * @enum {string}
             */
            reason: "no_grant" | "stale" | "principal" | "depth";
        };
        /** @description What an attach of the callee version would let it use. */
        DelegationPreview: {
            /** @description The items the person asking holds access to and could approve. */
            approvable: components["schemas"]["DelegationItem"][];
            /** Format: uuid */
            callee_application_id: string;
            callee_name: string;
            /** Format: uuid */
            callee_version_id: string;
            closure: components["schemas"]["DelegationClosureNode"][];
            /** @description The SHA-256 of what the callee version holds. */
            digest: string;
            existing?: components["schemas"]["DelegationGrant"];
            /**
             * @description The governed profile is on: an attach records a change request that a
             *     different approver decides, and the person asking cannot approve it
             *     directly.
             */
            governed: boolean;
            items: components["schemas"]["DelegationItem"][];
            /** @description The items the person asking does not hold; an approval by them leaves these out. */
            withheld: components["schemas"]["DelegationItem"][];
        };
        /** @description The ADR-0025 `device_revoked` answer: FLAT, unlike the nested error envelope, so a native client tells "wipe local data" (`error` is the string device_revoked) from "refresh once" (`error` is an object). Sent only for native credentials, with `WWW-Authenticate: Bearer error="invalid_token", error_description="device_revoked"`. NOTE(W2): internal/api/middleware/auth.go:453 (`DeviceRevokedBody`). */
        DeviceRevokedError: {
            /** @description Always device_revoked. */
            error: string;
            error_description?: string;
        };
        /** @description The public discovery document served at `/.well-known/elitea-client` (ADR-0025 decision 1). The key set is a contract: adding a key is additive, renaming or removing one bumps `client_contract`. NOTE(W2): marshalled from internal/api/v2/discovery/document.go:36 (`Document`). */
        DiscoveryDocument: {
            attachments: components["schemas"]["ClientAttachmentPolicy"];
            /** @description Absolute, content-addressed URL of the brand pack JSON (`.../api/v2/branding/pack.json?v=<etag>`). */
            brand_pack_url: string;
            /**
             * @description The client contract version this server speaks (ADR-0025 decision 6).
             * @example 1.0
             */
            client_contract: string;
            client_policy: components["schemas"]["ClientPublicPolicy"];
            /**
             * @description Who operates the deployment (ELITEA_DEPLOYMENT_KIND).
             * @enum {string}
             */
            deployment_kind: "saas" | "self_hosted";
            /** @description The product name from the resolved brand pack. */
            display_name: string;
            /** @description Registered, enabled client id → the effective minimum version this deployment serves that client: the higher of `client_policy.min_client_version` and the client's own minimum. A client with no effective minimum is absent, so a client reads its own entry and falls back to `client_policy.min_client_version`. Always an object. */
            min_client_version: {
                [key: string]: string;
            };
            /** @description The native authorization endpoints, or null while no native client is registered on this deployment. */
            native_auth: components["schemas"]["NativeAuthEndpoints"] | null;
            /**
             * @description The server release as `major.minor` only (the full build string is admin-only), or `dev` for a build without a release version.
             * @example 1.62
             */
            server_version: string;
        };
        DraftConversationTurn: {
            content: string;
            /** @enum {string} */
            role: "user" | "assistant";
        };
        /** @description The model override, the same subset predict_llm honours. When it is absent the gateway answers with its own model-resolution error rather than this service guessing a model on the caller's behalf. */
        DraftLlmSettings: {
            max_tokens?: number;
            model_name?: string;
            /**
             * @description The thinking setting (ADR-0038 decision 1): auto, off, low, medium, high, xhigh or max. A stored none reads as off. Not an enum in this schema, because the field was a free string in client contract 1 and an enum would narrow it. The model's catalogue reasoning_control translates it: reasoning_effort for effort and budget, chat_template_kwargs.enable_thinking for toggle, nothing for a fixed form. auto thinks at the medium level, as one call has no steps. 400 for any other value, for off on a model that always thinks, and for a level on a model that cannot think (internal/api/v2/predict/reasoning.go). Absent sends nothing.
             * @example auto
             */
            reasoning_effort?: string;
            temperature?: number;
        };
        /** @description Immutable Test identity. Main derives actor and project from authenticated authority. */
        EditorTestContext: {
            /** Format: uuid */
            actor_id: string;
            /** Format: uuid */
            application_id: string;
            /** Format: uuid */
            application_version_id: string;
            /** Format: uuid */
            project_id: string;
            /** @enum {integer} */
            revision: 1;
        };
        EditorTestInputReference: {
            bundle_id: string;
            content_digest: string;
            entry_id: string;
            immutable_version: string;
        };
        /** @description Existing admitted run. Reading or observing this row creates no work. */
        EditorTestRun: {
            /** Format: date-time */
            admitted_at: string;
            can_control: boolean;
            desired_state: string;
            events_url?: string;
            execution_generation: string;
            execution_id: string;
            input_reference: components["schemas"]["EditorTestInputReference"];
            /** @enum {string} */
            phase: "RUNNING" | "PAUSED" | "TERMINAL";
            /** Format: uuid */
            question_id: string;
            /**
             * Format: uuid
             * @description Original response group for this execution and generation. Never substitute a newer response.
             */
            response_message_group_id?: string;
            /** Format: uuid */
            response_message_id: string;
            /** Format: date-time */
            settled_at?: string | null;
            state: string;
            /** @description Visible persisted trace exists and the original response still matches this execution and generation. Omission on older Main versions means unavailable. */
            trace_available?: boolean;
        };
        EditorTestRunsPage: {
            has_more: boolean;
            limit: number;
            offset: number;
            rows: components["schemas"]["EditorTestRun"][];
        };
        /** @description The artifact API's error envelope. Distinct from the legacy ErrorResponse ({"error": "message"} — a plain string) used by every other operation in this spec; this is a deliberately richer, typed shape scoped to the new artifact operations only. */
        Error: {
            error: {
                /** @enum {string} */
                code: "NotFound" | "AlreadyExists" | "AccessDenied" | "InvalidArgument" | "InvalidKey" | "TooLarge" | "QuotaExceeded" | "PreconditionFailed" | "NotImplemented" | "Internal" | "DigestMismatch" | "MediaTypeMismatch" | "multipart_not_available";
                /** @description Closed set — one optional key. Not an open map: `details` is populated at exactly one site in the service (internal/api/v2/artifacts/grants.go:339), so it is typed here rather than carrying an x-elitea-passthrough marker. Widen this schema, do not re-open it, if a future handler adds a second diagnostic key. */
                details?: {
                    /** @description The only diagnostic key any artifact handler emits. Set solely by rejectCommit (internal/api/v2/artifacts/grants.go:333-343), when a commitTransferGrant verification failure (TooLarge / MediaTypeMismatch / DigestMismatch / QuotaExceeded — its five call sites at grants.go:438, 450, 462, 468, 504) is followed by a FAILED cleanup delete of the just-uploaded object; the value is that delete's error string. Every other error response goes through writeError (internal/api/v2/artifacts/handler.go:100-104), which emits code+message only and no details member at all. */
                    cleanup_error?: string;
                };
                message: string;
            };
        };
        /** @description NOTE(W2): wire truth from pkg/apierr/apierr.go:47-59 (apierr.Write encodes `{"error": message}`) and the handlers' inline `map[string]any{"error": ...}` writes. No operation documented in this spec emits the compatibility `ok` field via THIS schema; the five social/handler.go 500 sites (:268, 301, 321, 341, 419) use the named `SocialActionErrorResponse` schema instead (see there), and five more UNDOCUMENTED sites remain on toolkits/handler.go (:286, 312, 324, 350, 362). */
        ErrorResponse: {
            /** @description Human-readable error message */
            error: string;
            /** @description Only on a 400 for a text property over its length limit (client contract 1.52): the request property, e.g. `name` or `description`. */
            field?: string;
            /** @description Only with `field`: the limit in characters. An entity name is at most 128 characters and a description at most 2000. */
            max_length?: number;
            /** @description Only on an answer of the shared error writer (client contract 1.102): the request's support reference, `sr-` and 16 hex characters, the value of the `X-Elitea-Support-Ref` response header. The header stays the reliable source; quote this value to support. */
            support_ref?: string;
            /** @description Only beside `support_ref`, and only when the request was traced (client contract 1.102, ADR-0058 E8.20): the trace id of the server's request span, 32 lower-case hex characters, so a reported error joins its trace. Absent when the request had no valid trace context. It is never the span id, and a caller's `traceparent` is reflected only when the caller was signed in and its trace was continued. */
            trace_id?: string;
        };
        /** @description Client contract 1.11. The body of forkConversation. An absent body forks the whole conversation with the default name. */
        ForkConversationRequest: {
            /** @description A rewind's summary of the abandoned turns, in the runtime's shared v1 context summary record (`version` 1, exactly its keys, at most 24 entries per array, 2048 bytes per string and 32 KiB in all). Absent: the server builds one from those turns' text. With another mode, or not a valid record, it answers 400. */
            branch_summary?: {
                /** @description Always 1. */
                version: number;
            } & {
                [key: string]: unknown;
            };
            /**
             * Format: uuid
             * @description An idempotency key. A request whose `fork_id` already made a fork of the caller answers that fork (201, its row now, with an empty `forked_messages`) and copies nothing; one that made a fork of another source, fork point or mode answers 409 `fork_id_conflict`.
             */
            fork_id?: string;
            /**
             * Format: uuid
             * @description The fork point: the id of a message group of the source conversation, a user message or an assistant message. Absent: the whole conversation.
             */
            message_id?: string;
            /** @description `fork` (the default) or `rewind`. A rewind is a fork that also records the abandoned turns after the fork point as `forked_from.branch_summary`; it needs `message_id`. Any other value answers 400. */
            mode?: string;
            /** @description The new conversation's name. Absent: the source name with " (fork)" added ("New conversation (fork)" when the source name is blank). Trimmed; blank, longer than 128 characters or with a control character answers 400. */
            name?: string;
        };
        /**
         * @example {
         *       "user_description": "Make it also name the on-call engineer.",
         *       "conversation_history": [
         *         {
         *           "role": "user",
         *           "content": "An agent that triages incidents."
         *         }
         *       ],
         *       "current_draft": {
         *         "name": "Incident Triager",
         *         "description": "Sorts new incidents by severity.",
         *         "instructions": "Assign a severity."
         *       }
         *     }
         */
        GenerateApplicationDraftStreamRequest: {
            /** @description The builder conversation so far, oldest first. At most 20 turns; entries with an empty role or content are dropped. */
            conversation_history?: components["schemas"]["DraftConversationTurn"][];
            current_draft?: components["schemas"]["AgentDefinition"];
            llm_settings?: components["schemas"]["DraftLlmSettings"];
            /** @description True when the reviewer removed the persona from the draft. The model is told not to write one and the answer carries none. A `current_draft.soul` that fails the soul rules is refused with 422 and the soul's own code instead of being dropped. */
            soul_declined?: boolean;
            /** @description This turn's request, in plain text. Required and non-blank. */
            user_description: string;
        };
        GenerateConversationNameRequest: {
            /**
             * @description The name the client gave the conversation; the route renames only while the stored name is this one.
             * @example how do I rotate the gateway's TLS
             */
            expected_name: string;
        };
        GeneratedConversationName: {
            /**
             * @description The conversation's name after the call (the generated title, or the name it kept).
             * @example Gateway TLS certificate rotation
             */
            name: string;
            /**
             * @description This call set the name.
             * @example true
             */
            renamed: boolean;
        };
        /** @description On an agent's answer (ADR-0043 decision 5): how many sources the answer cites and which statements have no citation. Present only when the agent's version sets `meta.citations` to `required` and the model saw at least one tool result; absent, not zero, otherwise. There is no confidence score. A cited source does not prove that the source supports the statement. Main stores the worker's value after it checks the shape (internal/infra/db/repos/agent_grounding.go). */
        GroundingIndicator: {
            /** @description The statements of the answer: sentences outside code blocks, headings and tables that are not questions or lead-ins ending with a colon. */
            claim_spans: number;
            /** @description Markers whose number names no source. */
            invalid_markers: number;
            /** @description The tool results the model saw, numbered 1, 2, 3 in request order. */
            sources_available: number;
            /** @description The distinct sources the answer cites with a valid `[n]` marker. */
            sources_cited: number;
            /** @description The first 64 statements without a citation, in answer order, as UTF-16 code unit offsets into the stored answer text. */
            uncited: {
                end: number;
                start: number;
            }[];
            /** @description The statements without a valid citation marker. */
            uncited_spans: number;
            /** @enum {integer} */
            version: 1;
        };
        /** @description The 400 answer to a native client whose `X-Client-Version` does not parse (ADR-0025 decision 5). NOTE(W2): internal/api/middleware/client_version.go:190 (`WriteInvalidClientVersion`). */
        InvalidClientVersionError: {
            /** @description Always invalid_client_version. */
            error: string;
            error_description: string;
        };
        /** @description The 400 answer of listPublicApplications. A query parameter outside its allowlist or range answers `error: invalid_query_parameter` with `param` naming it and `msg` saying what it must be; the version gate answers `error: invalid_client_version` with no `param`. NOTE(W2): internal/api/v2/eliteacore/public_applications.go:280 (`writePublicApplicationsQueryError`). */
        InvalidQueryParameterError: {
            error: string;
            error_description: string;
            msg?: string;
            param?: string;
        };
        ListObjectsResponse: {
            common_prefixes: string[];
            /** @description Omitted when the listing is exhausted (S9). */
            next_cursor?: string;
            objects: components["schemas"]["ObjectSummary"][];
        };
        LlmSettings: {
            max_tokens?: number;
            model_name?: string;
            /**
             * Format: uuid
             * @description Stored as string or number depending on writer; ExportImportGet normalizes float64 to a numeric string (internal/api/v2/eliteacore/handler.go:2590-2597).
             */
            model_project_id?: string;
            /** @description One of auto, off, low, medium, high, xhigh or max (ADR-0038 decision 1). A stored none reads as off. auto lets the runtime choose per step from the model's reasoning_control. A save refuses off on a fixed_on model and a level on a fixed_off model. A model whose reasoning_control is effort, budget or undeclared takes no temperature beside a thinking setting (anything other than off): the native worker refuses a profile carrying both (services/ elitea-worker-rust/src/agents/assembly.rs, parse_reasoning_effort), and the web write path encodes the same rule (apps/elitea-web/src/ shared/api/agentLlmSettings.ts, selectEffortAndTemperature). A toggle or fixed model takes both. */
            reasoning_effort?: string;
            temperature?: number;
            top_p?: number;
        } & {
            [key: string]: unknown;
        };
        /** @description Client contract 1.5 (ADR-0029 decision 6). What a desktop app may do on the user's machine. The desktop enforces every field. The server enforces only `allowed`: it refuses a local turn start while it is false. A local turn's audit records what the client reports, which the server cannot verify. NOTE(W2): internal/platformconfig/nativeclientpolicy.go:110 (`LocalWorkPolicy`). */
        LocalWorkPolicy: {
            /** @description Local work is permitted. Default false. */
            allowed: boolean;
            /** @description Client contract 1.39 (ADR-0048 decision 8). The desktop browser pane and its toolset exist for local threads. Default true. Only with `allowed`. */
            browser?: boolean;
            /** @description Client contract 1.39. The agent may drive the browser pane; off, the person can still browse. Default true. Only with `browser`. */
            browser_agent?: boolean;
            /** @description Client contract 1.39. When non-empty, the only hosts the pane loads: `example.com` (it and every host under it) or `*.example.com` (only the hosts under it), lowercase, no scheme, port or address. A ceiling, not an approval. A stored list whose every entry is invalid is sent as `["no-host.elitea.invalid"]`, never as no ceiling. */
            browser_allow_domains?: string[];
            /** @description Client contract 1.39. Hosts the pane never loads, in the same form. A deny wins over an allow. */
            browser_deny_domains?: string[];
            /** @description Client contract 1.39. Plain `http` pages may load. Default false. */
            browser_http?: boolean;
            /** @description Client contract 1.39. Loopback and private addresses (and the names private by definition, `localhost`, `.local`, ...) may load. Link-local and the other forbidden ranges never do. Default false. */
            browser_private_network?: boolean;
            /** @description Client contract 1.8 (ADR-0034 decision 11). A Local work thread may be sent to the cloud executor. Default false. The server refuses a send while it is false; the platform and project settings narrow it further. */
            cloud_handoff: boolean;
            /** @description A workspace folder may be synced to an artifact bucket. Default false. */
            cloud_sync: boolean;
            /** @description Command patterns that run without asking the user. At most 200 patterns of at most 512 bytes. Applied before workspace and user rules. */
            command_allow: string[];
            /** @description Command patterns that never run. A deny wins over an allow. Same bounds. */
            command_deny: string[];
            /** @description Client contract 1.36 (ADR-0047 decision 3). Local turns may see and act on the user's other applications through the platform's accessibility interface. Absent or false is off (the default): the app does not offer the computer tools and denies their calls. The user also turns it on per device and approves each application; an unattended run never acts on one. */
            computer_use?: boolean;
            /** @description Client contract 1.36. When not empty, the only applications computer use may read or act on, by bundle id (com.apple.mail) or bundle id prefix (com.example.*). At most 200 entries of at most 255 bytes. Absent or empty: no ceiling. A ceiling, not an approval: the user is still asked per application. */
            computer_use_apps_allow?: string[];
            /** @description Client contract 1.36. Applications computer use never reads or acts on, by bundle id or prefix, whatever the allow list says. The app always adds its own platform list (itself, password managers, terminals, Screen Time, the login window and the security panes of System Settings), which no policy removes. Same bounds. */
            computer_use_apps_deny?: string[];
            /**
             * @description Client contract 1.67 (ADR-0061 decision 5b). A person may mark one desktop folder trusted ("no sandbox"): its commands then run as the person's own processes, still under approvals, the person's rules and `command_deny`. Default true, but effective only while `max_sandbox_mode` is `full-access` and `network` and `shell` are true. When the policy stops allowing it, the desktop suspends every trusted folder until the person confirms again. Absent reads as false on the desktop.
             * @example true
             */
            folder_trust?: boolean;
            /**
             * @description Client contract 1.69 (ADR-0061 amendment of 2026-11-26). A person may run a desktop thread in Full auto: it answers every approval question Bypass answers, and also those the trusted folder's "read untrusted, then act" gate asks, except a built-in hard-deny list. Default true. False hides the mode, the desktop refuses a turn in it and decides as Bypass. Absent reads as false on the desktop.
             * @example true
             */
            full_auto?: boolean;
            /** @description Client contract 1.22. Local turns may use the host_intel toolkit (internet host search and lookup through Shodan). Absent or false is off (the default); the server refuses a remote host_intel call while it is false. */
            host_intel?: boolean;
            /** @description Client contract 1.9. The user may add vectors to a local index with an embedding model that runs on the device (nothing leaves it). Default true. Embeddings stay off per workspace until the user turns them on and picks a model. */
            index_local_embeddings: boolean;
            /** @description Client contract 1.9. Where the app downloads the on-device embedding models from instead of Hugging Face: an https base URL laid out as the Hugging Face CDN (<base>/<repo>/resolve/<revision>/<file>). Empty (the default) is Hugging Face. Every file is checked against the SHA-256 the app pins. */
            index_model_mirror_url: string;
            /** @description Client contract 1.9. The user may embed a local index through this deployment's /llm/v1/embeddings route, which receives the workspace's text. Default false. While it is false the app drops the vectors made that way. */
            index_remote_embeddings: boolean;
            /** @description The app may build a local index of a workspace. Default true. */
            local_index: boolean;
            /** @description The user may configure local (stdio) MCP servers. Default false. */
            local_mcp: boolean;
            /** @description The widest sandbox mode a local command may use: `read-only`, `workspace-write` (the default) or `full-access`. A user may always choose a narrower one. Treat an unknown value as `read-only`. */
            max_sandbox_mode: string;
            /** @description Local turns may save to the user's cloud memory. Recall is always allowed. Default true. */
            memory_write: boolean;
            /** @description Sandboxed local commands may reach the network. Default false. */
            network: boolean;
            /** @description Path patterns local tools must not read or write. Same bounds. */
            path_deny: string[];
            /** @description Local turns may run shell commands. Default true. */
            shell: boolean;
            /** @description Client contract 1.22. Local turns may use the web toolkit (web_search, web_fetch), which sends the turn's queries and URLs to third-party providers. Absent or false is off (the default); the server also refuses a remote web call of a turn while it is false (403 local_work_policy_refused). */
            web?: boolean;
        };
        /** @description Client contract 1.12. The body of markConversationRead. An absent body, or an absent `message_id`, reads the conversation up to now. */
        MarkConversationReadRequest: {
            /**
             * Format: uuid
             * @description The id of a message group of the conversation: the caller read the conversation up to and including that message.
             */
            message_id?: string;
        };
        /** @description One facet value and how many listings carry it. Each count honours every search filter except the facet it belongs to. */
        MarketplaceFacetCount: {
            count: number;
            /** @description The text to show. */
            label: string;
            /** @description The filter value to send back. */
            value: string;
        };
        /** @description The counts behind the Browse sidebar (internal/marketplace/search.go Facets). */
        MarketplaceFacets: {
            categories: components["schemas"]["MarketplaceFacetCount"][];
            /** @description Listings the project in the path has already hired or added. */
            hired_here: number;
            kinds: components["schemas"]["MarketplaceFacetCount"][];
            /** @description The 50 publishers with most listings. `value` is the publisher id. */
            publishers: components["schemas"]["MarketplaceFacetCount"][];
            /** @description Toolkit and MCP types the listings need. */
            required_types: components["schemas"]["MarketplaceFacetCount"][];
            /** @description The 50 most used tags. */
            tags: components["schemas"]["MarketplaceFacetCount"][];
            /** @description Listings per risk tier (low, medium, high, critical). */
            tiers: components["schemas"]["MarketplaceFacetCount"][];
        };
        /** @description The Feedback section of a listing (internal/api/v2/eliteacore/marketplace_feedback.go). */
        MarketplaceFeedback: {
            /** @description The caller is the publisher or an administrator. */
            can_flag: boolean;
            /** @description The caller is a platform administrator and may hide an item. */
            can_moderate: boolean;
            /** @description The caller is the publisher. */
            can_reply: boolean;
            /** @description The caller's project hired the listing and the caller is not its publisher. */
            can_review: boolean;
            items: components["schemas"]["MarketplaceFeedbackItem"][];
            /** @description The caller's own review, wherever it falls in the list. Null when they wrote none. */
            my_review: components["schemas"]["MarketplaceFeedbackItem"] | null;
            overall: components["schemas"]["MarketplaceRatingBucket"];
            /** @description The versions the caller's project hired. Empty when it never hired the listing. */
            review_versions: components["schemas"]["MarketplaceReviewVersion"][];
            signals: components["schemas"]["MarketplaceSignalsSet"];
            total: number;
            /** @description One bucket per version, newest first. */
            versions: components["schemas"]["MarketplaceRatingBucket"][];
        };
        /** @description Who an item is from, as a reader may see it (internal/marketplace/feedback.go). */
        MarketplaceFeedbackAuthor: {
            /** @description `person` for a review; `agent` or `policy` for a workforce report. */
            kind: string;
            /** @description A person's name for a review. For a workforce report it is the label "Workforce report from a hiring project". It is never a project's name. */
            name: string;
        };
        /** @description One item of feedback. It never carries a project id or a project name (internal/marketplace/feedback.go FeedbackItem). */
        MarketplaceFeedbackItem: {
            author: components["schemas"]["MarketplaceFeedbackAuthor"];
            body: string;
            /** Format: date-time */
            created_at: string;
            /** @description Shown to the publisher and to a moderator. */
            flag_reason?: string;
            flagged: boolean;
            /** @description Shown to a moderator. */
            hide_reason?: string;
            /** Format: uuid */
            id: string;
            /** @description `review`, `workforce_report` or `signal`. */
            kind: string;
            /** @description A review the caller wrote, or a report the caller's project wrote. */
            mine: boolean;
            /** @description A report: `kept`, `demoted` or `dismissed`. */
            outcome?: string;
            /** @description 1 to 5 for a review; null for a workforce report. */
            rating: number | null;
            reason_code?: string;
            reply: components["schemas"]["MarketplaceFeedbackReply"] | null;
            scorecard?: components["schemas"]["MarketplaceFeedbackScorecard"];
            stage?: string;
            /** @description `visible`, or `hidden` (shown to a moderator and to the author only). */
            state: string;
            /** Format: date-time */
            updated_at: string;
            /** Format: uuid */
            version_id: string;
            version_name: string;
        };
        /** @description The publisher's one reply to an item (internal/marketplace/feedback.go). */
        MarketplaceFeedbackReply: {
            body: string;
            /** Format: date-time */
            created_at: string;
        };
        /** @description The platform-computed summary of a workforce report (internal/marketplace/feedback.go CleanScorecard). Four numbers and nothing else: never a transcript, a prompt, tool arguments or memory. */
        MarketplaceFeedbackScorecard: {
            active_days?: number;
            breaker_trips?: number;
            cost_vs_median?: number;
            failure_rate?: number;
        };
        /** @description One hire of the listing in the project in the path (internal/marketplace/search.go). */
        MarketplaceHired: {
            /**
             * Format: uuid
             * @description The project agent or skill.
             */
            application_id: string;
            /** @description `install` or `fork`. */
            mode: string;
            /** Format: uuid */
            version_id: string;
            version_name: string;
        };
        /** @description A page of listings with the facet counts (internal/marketplace/search.go Search). */
        MarketplaceListingPage: {
            facets: components["schemas"]["MarketplaceFacets"];
            rows: components["schemas"]["MarketplaceListingSummary"][];
            total: number;
        };
        /** @description One listing as a card shows it (internal/marketplace/search.go). */
        MarketplaceListingSummary: {
            category: string;
            /** @description The newest version that is neither yanked nor withdrawn. Null when none is left. */
            current_version?: components["schemas"]["MarketplaceVersionRef"] | null;
            description: string;
            /**
             * Format: uuid
             * @description The public catalogue agent or skill. Try in chat, likes and the public read use it.
             */
            entity_id: string;
            featured: boolean;
            has_write_tools: boolean;
            /** @description Hires in the project in the path; empty when none. */
            hired: components["schemas"]["MarketplaceHired"][];
            /** @description Projects that hired or added it. */
            hires: number;
            icon_url?: string | null;
            /**
             * Format: uuid
             * @description The listing id.
             */
            id: string;
            is_liked: boolean;
            /** @description `agent` or `skill`. */
            kind: string;
            likes: number;
            name: string;
            publisher?: components["schemas"]["MarketplacePublisher"] | null;
            /** @description Average review rating; null until reviews exist (ADR-0051 M5). */
            rating_avg?: number | null;
            rating_count: number;
            required_types: string[];
            /** @description `listed` or `delisted`. */
            state: string;
            tags: string[];
            /** @description The risk tier at the source (low, medium, high, critical). */
            tier: string;
        };
        /** @description The person who published the listing (internal/marketplace/search.go). */
        MarketplacePublisher: {
            /** Format: uuid */
            id: string;
            name: string;
        };
        /** @description The rating distribution of one version, from the visible reviews (internal/marketplace/feedback.go RatingBucket). */
        MarketplaceRatingBucket: {
            /** @description The number of reviews with one star, two, three, four and five. */
            distribution: number[];
            rating_avg: number | null;
            rating_count: number;
            /** @description Visible workforce reports. */
            report_count: number;
            /**
             * Format: uuid
             * @description The listing version of the bucket; null on the overall bucket, which sums every version.
             */
            version_id: string | null;
            version_name: string;
        };
        /** @description A version the caller's project hired (internal/marketplace/feedback.go ReviewableVersions). */
        MarketplaceReviewVersion: {
            /** Format: uuid */
            id: string;
            name: string;
        };
        /** @description The daily signals of a listing or a version (internal/marketplace/signals.go). */
        MarketplaceSignals: {
            active_hires: number;
            day: string;
            /** @description Dismissed over every hire; null with no hire. */
            dismissal_rate: number | null;
            dismissed: number;
            hires_total: number;
            /** @description True when the daily routine has not written a row yet and the figures were computed at the request. */
            live: boolean;
            /** @description Of the cohort, the share still active on day 30; null with an empty cohort. */
            retention_30d: number | null;
            /** @description Hires at least 30 days old. */
            retention_cohort: number;
            /** @description Of those, the share now on the current version. */
            upgrade_adoption: number | null;
            /** @description Active hires made before the current version was published. */
            upgrade_eligible: number;
        };
        /** @description The signals of a listing and of each version (internal/marketplace/signals.go). */
        MarketplaceSignalsSet: {
            listing: components["schemas"]["MarketplaceSignals"];
            /** @description By version id. A version that was never hired has no entry. */
            versions: {
                [key: string]: components["schemas"]["MarketplaceSignals"];
            };
        };
        /** @description A listing version by name (internal/marketplace/search.go). */
        MarketplaceVersionRef: {
            /**
             * Format: uuid
             * @description The catalogue version id.
             */
            id: string;
            name: string;
            /** Format: date-time */
            published_at: string;
        };
        /** @description The user's default context-management settings, stored in centry.social_users.default_context_management (jsonb) and edited by Settings > Memory. Every property is optional: absent means "the user has no opinion", which resolves to the platform default, and is a different answer from an explicit false or zero. Ranges are enforced on write (internal/domain/contextsettings); an out-of-range value is refused with {"error", "field"}. `enable_context_editing` is not in the legacy runtime's ContextManagementModel but IS read out of the same dict by set_context_strategy, and the Memory page has always sent it. */
        MemoryContextManagement: {
            /**
             * @description Balanced caps the combined context window at 272000 tokens or the model window, whichever is smaller. Full uses the model window. Both reserve model output and a safety margin before calculating usable input. Absent legacy selections resolve to balanced.
             * @enum {string}
             */
            budget_mode?: "balanced" | "full";
            enable_context_editing?: boolean;
            enabled?: boolean;
            /**
             * @deprecated
             * @description Legacy preference. New execution budgets use budget_mode.
             */
            max_context_tokens?: number;
            preserve_recent_messages?: number;
        };
        /** @description One persistent, cross-conversation personal memory (#870). internal/api/v2/memories/handler.go. Scoped to (project, the authenticated caller) — never readable or writable cross-user. `enabled=false` keeps the entry without letting it reach a chat turn's recall (internal/application/agentexecution's CurrentMemoryRecallResolver). NOT the same feature as the `memory` TOOLKIT type (integrations/toolkits/memory_toolkit) — that is an agent-scoped key/value store the LLM calls as a tool mid-turn; this is read passively, before a turn starts. */
        MemoryEntry: {
            /** @description The remembered fact's text. Refused past 4000 characters (memories.MaxContentBytes). */
            content: string;
            /** Format: date-time */
            created_at: string;
            enabled: boolean;
            /** Format: uuid */
            id: string;
            /** Format: uuid */
            project_id: string;
            /**
             * Format: uuid
             * @description The conversation this memory was captured from, when it was saved via the "Remember this" message action (chat_conversations.uuid). Absent when typed directly into the settings panel. Informational only — the source conversation may since have been deleted (tenant/0137_personal_memory_entries.sql's own header explains why this deliberately holds no foreign key).
             */
            source_conversation_id?: string | null;
            /** @description Free-form labels for the settings panel's own search/filter. Never more than 16 (memories.MaxTags). */
            tags: string[];
            /** Format: date-time */
            updated_at: string;
        };
        MemoryEntryList: {
            items: components["schemas"]["MemoryEntry"][];
            total: number;
        };
        /** @description The body for both `createMemory` and `updateMemory`. `updateMemory` is a FULL-RECORD replace (matches the settings panel's edit dialog and its per-row enable/disable Switch, which both send the whole record), so `content` is required on both. */
        MemoryEntryWriteRequest: {
            content: string;
            /** @description Defaults to `true` when omitted on create; on update it is a full-record field like the rest. */
            enabled?: boolean;
            /** Format: uuid */
            source_conversation_id?: string;
            tags?: string[];
        };
        /** @description The user's default summarization settings, stored in centry.social_users.default_summarization (jsonb) and edited by Settings > Memory. The legacy runtime's SummarizationModel, field for field. Three of these flatten into a conversation's `context_strategy.summary_llm_settings` when one is resolved: summary_model_name -> model_name, summary_model_project_id -> model_project_id, target_summary_tokens -> max_tokens. */
        MemorySummarization: {
            enable_summarization?: boolean;
            min_messages_for_summary?: number;
            summary_instructions?: string;
            summary_model_name?: string;
            /** Format: uuid */
            summary_model_project_id?: string;
            summary_trigger_ratio?: number;
            target_summary_tokens?: number;
        };
        /** @description One user's like/dislike + optional comment on a message (#880). `rating` is never `0` — the stored row's own CHECK constraint refuses it (tenant/0135_chat_message_feedback.sql) — only its ABSENCE (no `mine` on the summary) means "not rated". */
        MessageFeedback: {
            comment?: string;
            /**
             * @description -1 = dislike, 1 = like.
             * @enum {integer}
             */
            rating: -1 | 1;
        };
        MessageFeedbackRequest: {
            /** @description Optional. Refused with a 400 past 2000 characters (messageFeedbackCommentMaxLen). */
            comment?: string;
            /**
             * @description -1 = dislike, 1 = like. Any other value is a 400.
             * @enum {integer}
             */
            rating: -1 | 1;
        };
        /** @description What every message-feedback endpoint answers: the aggregate like/dislike counts across every user who has rated this message, plus the CALLING user's own feedback. The client's hover tooltip reads the counts; the thumbs buttons' highlighted state reads `mine`. */
        MessageFeedbackSummary: {
            dislikes: number;
            likes: number;
            mine?: components["schemas"]["MessageFeedback"] | null;
        };
        /**
         * @description One skill a run applied (`metadata.invoked_skills`). NOTE(W2): internal/infra/db/repos/agent_skills.go:19 (`currentAgentInvokedSkill`).
         * @example {
         *       "skill_id": "0acf31b0-f480-4d3a-bf3e-0d86c54029af",
         *       "name": "DeployCheck",
         *       "icon_meta": null,
         *       "loaded_by_model": true,
         *       "skill_version_id": "0449c83b-f9d9-4851-8c19-d41be4c5fcc6"
         *     }
         */
        MessageInvokedSkill: {
            icon_meta?: {
                [key: string]: unknown;
            } | null;
            /** @description Client contract 1.121 (ADR-0050 amendment 3, decision 7). The model loaded this skill from the skill catalogue: show "Skill: name, used by the model". Absent for a skill the person or the agent applied. */
            loaded_by_model?: boolean;
            name: string;
            /** Format: uuid */
            skill_id: string;
            /**
             * Format: uuid
             * @description Client contract 1.121. The skill version the model read; set with `loaded_by_model`.
             */
            skill_version_id?: string;
        };
        MessageTraceListing: {
            rows: components["schemas"]["MessageTraceStep"][];
            /** @description Null unless include_total=true was requested. */
            total: number | null;
        };
        /** @description The light projection of a chat_message_trace_step row: what a resting chip draws, plus what orders it. */
        MessageTraceStep: {
            /** @description For a `tool_call` step the keys a client renders are typed below (client contract 1.1); every other key is display-only and may change. */
            attrs?: ({
                metadata?: {
                    display_name?: string;
                    /** @description The tool's own name when `tool_name` is a prefixed one. */
                    original_name?: string;
                    /** @description The sub-agent that ran the tool. */
                    parent_agent_name?: string;
                    /** @description The toolkit the tool belongs to. */
                    toolkit_name?: string;
                    toolkit_type?: string;
                } & {
                    [key: string]: unknown;
                };
                /** @description Contract 1.2. Present on a tool call that paused for the user: the `interrupt_id` of the approval card it waited on and the `guardrail_type` (`sensitive_tool`, `clarifying_question`). */
                pause?: {
                    guardrail_type?: string;
                    interrupt_id?: string;
                };
                response_metadata?: {
                    [key: string]: unknown;
                };
                tool_meta?: {
                    display_name?: string;
                    name?: string;
                } & {
                    [key: string]: unknown;
                };
                /** @description Present on a tool call whose output was chunked: how many of its `total` chunks were `received`, and whether the reassembly is `complete` (its SHA-256 matched). */
                tool_output_chunks?: {
                    complete?: boolean;
                    received?: number;
                    /** @description A NUL byte was stripped from at least one chunk. */
                    sanitized?: boolean;
                    tool_output_sha256?: string;
                    total?: number;
                };
            } & {
                [key: string]: unknown;
            }) | null;
            /** @description For a tool call: `stop`, `error`, or (contract 1.2) a pause reason — `awaiting_approval`, `awaiting_input`, `interrupted`. A client treats an unknown value by `is_error`. */
            finish_reason?: string | null;
            /** Format: date-time */
            finished_at?: string | null;
            /** Format: uuid */
            id: string;
            /** @description True for a tool call that failed. A call that paused for the user (contract 1.2, `finish_reason` `awaiting_approval`, `awaiting_input` or `interrupted`) is not an error. */
            is_error: boolean;
            /** @description `tool_call` or `thinking_step`. */
            kind: string;
            /** Format: uuid */
            message_group_id: string;
            model_name?: string | null;
            parent_agent_call_id?: string | null;
            parent_agent_name?: string | null;
            /** Format: date-time */
            started_at?: string | null;
            step_type?: string | null;
            tool_name?: string | null;
        };
        MessageTraceStepDetail: components["schemas"]["MessageTraceStep"] & {
            text?: string | null;
            thinking?: string | null;
            tool_inputs?: unknown;
            tool_output?: string | null;
        };
        MonitoringNotice: {
            /**
             * @description True while answers in the project's chats may be scored.
             * @example false
             */
            chat_history_scored: boolean;
        };
        /** @description Endpoints of the native authorization server (ADR-0025 decision 3). Every URL is absolute. NOTE(W2): internal/api/v2/discovery/document.go:54 (`NativeAuth`). */
        NativeAuthEndpoints: {
            authorization_endpoint: string;
            code_challenge_methods_supported: string[];
            /** @description The deployment origin; a client compares an authorization response's `iss` (RFC 9207) against it. */
            issuer: string;
            revocation_endpoint: string;
            token_endpoint: string;
        };
        /** @description The server-driven native client policy (ADR-0025 decision 5), the `native_client_policy` admin Configuration section. The device-side fields are enforced by the client; the server refuses versions below `min_client_version` with 426. Adding a field is additive; renaming or removing one bumps `client_contract`. NOTE(W2): internal/platformconfig/nativeclientpolicy.go:219 (`NativeClientPolicy`). */
        NativeClientPolicy: {
            /** @description Client contract 1.3. Dictation may use a recogniser that sends audio off the device (the platform's server recogniser or the workspace's transcription model). False means on-device recognition only. Default false. */
            allow_cloud_stt: boolean;
            /** @description Client contract 1.3. A notification may offer actions (mark read, open an approval). A decision always needs the app unlocked. Default true. */
            allow_notification_actions: boolean;
            /** @description When false, block screenshots and screen recording where the platform allows it. */
            allow_screenshots: boolean;
            /** @description Client contract 1.3. The system share sheet may send text, links, files and photos into the app. Default true. */
            allow_share_in: boolean;
            /** @description Client contract 1.3. Copy, share and export of messages and transcripts out of the app are allowed. Default true. */
            allow_share_out: boolean;
            /** @description Client contract 1.3. Widgets, home-screen quick actions and other surfaces outside the app may show conversation and agent titles. False means counts only. Default false. */
            allow_system_surfaces: boolean;
            /** @description Client contract 1.79 (ADR-0058 §12). The client telemetry policy of this device's own kind, which the server takes from the platform recorded on the device session at sign-in (macos, windows, linux: desktop; ios, android: mobile), not from any per-request value. That platform is what the device declared when it signed in: the policy is the consent rule an honest build applies, and the server's own checks bound what a report holds. Absent for a device of another platform, and from a server before 1.79. */
            client_telemetry?: components["schemas"]["ClientTelemetry"];
            /**
             * Format: int64
             * @description Lock the app after this many seconds in the background; 0 never locks. 0 to 86400.
             */
            idle_lock_seconds: number;
            local_work: components["schemas"]["LocalWorkPolicy"];
            /** @description The lowest version this deployment serves this client; empty means none. MAJOR.MINOR.PATCH with an optional -prerelease. */
            min_client_version: string;
            /** @description Client contract 1.3. What a notification shows on the lock screen: `none` (a generic text only, the default) or `title` (the conversation or item title). Message content is never shown. Treat an unknown value as `none`. */
            notification_preview: string;
            /** @description Whether attachments may be stored offline, or only messages. */
            offline_attachments: boolean;
            /**
             * Format: int64
             * @description The most the app may store for offline use, in megabytes.
             */
            offline_max_mb: number;
            /**
             * Format: int64
             * @description How long data may stay on the device without reaching the server; 0 disables offline storage. 0 to 90.
             */
            offline_retention_days: number;
            /** @description Refuse to run on a device without a passcode or biometric lock. */
            require_device_lock: boolean;
            /** @description Client contract 1.45 (ADR-0052 decision 7). The IT support line the apps show in About and Settings; empty means none. The same value as the discovery document's `client_policy.support_contact`. A device's managed `support_contact` wins over it. */
            support_contact?: string;
        };
        /** @description One native device session (refresh-token family). NOTE(W2): internal/api/nativeauth/devices.go:36 (`UserDevice`). */
        NativeDevice: {
            client_id: string;
            client_name: string;
            client_version: string;
            /** Format: date-time */
            created_at: string;
            /** @description The device whose token authenticated this request. */
            current: boolean;
            /**
             * Format: uuid
             * @description Client contract 1.148. The project a model endpoint sign-in bills. Null for every other session.
             */
            default_project_id: string | null;
            /** @description Client contract 1.148. The name of that project, given only to a viewer who belongs to it. Null when there is no default project or the viewer is not a member: the id is then all a client has. */
            default_project_name: string | null;
            /** @description The name the app claimed at sign-in. */
            device_name: string;
            /** Format: uuid */
            id: string;
            /**
             * @description Client contract 1.150. `app` for a native application, `mcp` for the session of an agent client.
             * @enum {string}
             */
            kind: "app" | "mcp";
            /** Format: date-time */
            last_seen_at: string;
            /** @description ios, android, macos, windows, linux or other. */
            platform: string;
            /** @description Client contract 1.148. The endpoint an `mcp` sign-in is for (the administration endpoint, a project's MCP server, or the model endpoint), as the address it was signed in for. Null for an application session. */
            resource: string | null;
            /** @description signed_out, user, admin, refresh_reuse, code_replay, user_deactivated, client_disabled, client_removed, expired or setting_off (the endpoint of an `mcp` session was turned off). */
            revoke_reason: string | null;
            /** Format: date-time */
            revoked_at: string | null;
            /** @description Client contract 1.150. What the person granted an `mcp` session. Empty for an application session. */
            scopes: string[];
        };
        /** @description NOTE(W2) internal/api/nativeauth/devices.go:108. */
        NativeDeviceList: {
            devices: components["schemas"]["NativeDevice"][];
        };
        /** @description RFC 6749 section 5.2 error of the native authorization endpoints. NOTE(W2): internal/api/nativeauth/token.go:271 (`writeOAuthError`). */
        NativeOAuthError: {
            /** @description The registered fault code of an invalid_target or access_denied refusal. Absent on the others. */
            code?: string;
            /** @description invalid_request, invalid_client, invalid_grant, unsupported_grant_type, invalid_target, access_denied, temporarily_unavailable or not_found. */
            error: string;
            error_description?: string;
        };
        /** @description The RFC 7009 revocation form. NOTE(W2) internal/api/nativeauth/token.go:277. */
        NativeRevokeRequest: {
            client_id: string;
            token: string;
            /** @description Ignored; the token's prefix decides. */
            token_type_hint?: string;
        };
        /** @description The token request form. NOTE(W2): internal/api/nativeauth/token.go:40 (`tokenParameters`). */
        NativeTokenRequest: {
            client_id: string;
            /** @description The client's version, recorded on the device (refresh_token grant). */
            client_version?: string;
            /** @description The authorization code (authorization_code grant). */
            code?: string;
            /** @description The PKCE verifier, 43 to 128 unreserved characters (authorization_code grant). */
            code_verifier?: string;
            /** @description authorization_code or refresh_token. */
            grant_type: string;
            /** @description The redirect URI the code was issued to (authorization_code grant). */
            redirect_uri?: string;
            /** @description The current refresh token (refresh_token grant). */
            refresh_token?: string;
            /** @description RFC 8707. Required from a client of the kind `mcp`, on both grants: the audience the person approved, which is one of the three resources of this deployment, `{origin}/mcp/console`, `{origin}/app/{project}/mcp` (the project id) and `{origin}/llm`. It is compared in its canonical form (scheme and host in lower case, no default port, no trailing slash, unreserved characters unescaped), so a trailing slash or a different case of the host names the same resource. A URI with a dot segment, an escaped separator, a query, a fragment or user information names none. A refresh keeps the resource of its session: it cannot move to another resource or project. A client of the kind `app` must not send it. Any other value, or one that is not the approved one, is invalid_target. */
            resource?: string;
        };
        /** @description A native token pair. Both tokens are opaque. NOTE(W2): internal/api/nativeauth/token.go:242 (`writeGrant`). */
        NativeTokenResponse: {
            /** @description Opaque bearer token, prefix elnat_. */
            access_token: string;
            /** @description The full native client policy, with `min_client_version` resolved for this client. Present on every token response of an `app` client; absent only if the policy could not be read since this server started, in which case the client keeps the policy it last received. */
            client_policy?: components["schemas"]["NativeClientPolicy"];
            /** @description The device session (refresh-token family) id. */
            device_id: string;
            /**
             * Format: int64
             * @description Seconds until the access token expires.
             */
            expires_in: number;
            /** @description Opaque refresh token, prefix elnrt_; rotated on every use. */
            refresh_token: string;
            /**
             * Format: int64
             * @description Seconds of idle time before the device must sign in again.
             */
            refresh_token_expires_in: number;
            /** @description The granted scopes, separated by spaces. Only for a client of the kind `mcp`, whose response has no client_policy. */
            scope?: string;
            /** @description Always Bearer. */
            token_type: string;
        };
        /** @description NOTE(W2): internal/api/v2/notifications/api.go:153 (`currentNotificationResponse`). In a list `created_at`/`updated_at` are RFC 3339 to the second; a single read keeps microseconds without a zone. */
        Notification: {
            created_at: string;
            event_type: string;
            /** Format: uuid */
            id: string;
            is_seen: boolean;
            /** @description Per `event_type`. For `chat_user_mentioned` (client contract 1.1) the server writes `conversation_id` (the conversation UUID), `message_id` (the mentioning message's `question_id`), `project_id`, `sender_user_id` and `sender` (internal/infra/db/repos/chat_mention_notification.go). A row a pre-Go deployment wrote carries no usable conversation id, `initiator_name` and no `sender`; getConversation resolves either id form, so open the conversation with whatever `conversation_id` holds. For `run_finished` (client contract 1.32, ADR-0045 decision 5) the server writes ids and the outcome only, never content: `outcome` (`completed`, `failed`, `waiting` or `limit_reached`), `limit` (`continuations`, `spend` or `deadline`, only for `limit_reached`), `project_id`, `conversation_uuid`, `thread_id` (a desktop chain, when known), `chain_root_execution_id`, `execution_id` (the chain's last run), `origin` (`cloud` or `desktop`) and `continuations` (internal/infra/db/repos/run_finished.go). One row per chain end. For `agent_heartbeat` (ADR-0050 decision 2) a proactive agent wrote to its owner: `conversation_id` (the home thread UUID), `message_id`, `project_id`, `application_id`, `agent_name`, `outcome` (`notify`, `act_degraded` or `paused`), `reason_code` `text` (the first 280 bytes of the message) and `message` (the agent's name, the text and an empty `[...]()` link to the conversation) (internal/infra/db/repos/agent_heartbeats.go, PostToOwner). For `chat_user_added` (issue 3706) another user added the recipient to a conversation, through createConversation's participants or addConversationParticipants; one row per person who was not a participant before, never the actor: `conversation_id` (the conversation UUID), `conversation_name`, `project_id`, `project_name`, `actor`, `initiator_name` (the actor's name, for readers that predate `actor`) and `message` ("<actor> added you to [<conversation>]() in the <project> project."; the `[...]()` link opens the conversation). For `user_was_added_to_some_project_as_teammate` (issue 3707) another user made the recipient a member of a project: a project invite, or a bulk invite pair that made them a member (a role added to a member, and a membership given provisionally under an elevation, write none); `project_id`, `project_name`, `actor`, `initiator_name` and `message` ("You have been added to [<project>]() project."; the link opens the project's chats). Both rows are written only for a member of the row's project. A row an older release wrote carries other keys (`users`, `initiator_name`) and may have no `message` (internal/infra/db/repos/membership_notification.go). */
            meta: {
                /** @description `chat_user_added` and `user_was_added_to_some_project_as_teammate` (issues 3706, 3707): who added the recipient. `name` is empty when it could not be resolved. */
                actor?: {
                    /** Format: uuid */
                    id: string;
                    name: string;
                };
                /** @description `chat_user_added`: the name of the conversation the recipient was added to. */
                conversation_name?: string;
                /** @description `chat_user_added` and `user_was_added_to_some_project_as_teammate`: the actor's name, the key older readers render. Rows a pre-Go deployment wrote for `chat_user_mentioned` carry it too. */
                initiator_name?: string;
                /** @description A sentence to show for the row. A `[text]()` span is a link whose target the client derives from the event type and the other keys. Not every event type writes one. */
                message?: string;
                /** @description `chat_user_added` and `user_was_added_to_some_project_as_teammate`: the name of the project. Empty when it could not be resolved. */
                project_name?: string;
                /** @description `chat_user_mentioned`: who mentioned the recipient. `name` is empty when it could not be resolved. */
                sender?: {
                    /** Format: uuid */
                    id: string;
                    name: string;
                };
            } & {
                [key: string]: unknown;
            };
            /**
             * Format: uuid
             * @description The project the notification is about, or null for a platform notification that no project owns, such as a personal access token about to expire or a security signal for a central auditor (ADR-0058 E11.5a, issue 2485). The database stores no project for such a row. Read `scope` to tell the two apart. Notifications belong to the user whatever the project: the project in the route is authorization context, and the list returns the caller's platform notifications with the others.
             */
            project_id: string | null;
            /**
             * @description Client contract 1.75 (ADR-0058 E11.5a, issue 2485). `project` when the notification names a project (`project_id` is a GUID), `platform` when it names none (`project_id` is null). The server always sends it. Parse it leniently: a later contract may add a value, and a client treats a value it does not know, or a missing member (a server before 1.75), by `project_id` alone (null is platform).
             * @enum {string}
             */
            scope?: "platform" | "project";
            updated_at: string | null;
            /** Format: uuid */
            user_id: string;
        };
        /** @description NOTE(W2): internal/api/v2/notifications/api.go:405 (`decodeCurrentNotificationBulkDelete`). */
        NotificationBulkDeleteRequest: {
            ids: string[];
        };
        /** @description NOTE(W2): internal/api/v2/notifications/api.go:383 (`decodeCurrentNotificationBulkUpdate`). */
        NotificationBulkSeenRequest: {
            /** @description The string `all`, or an array of notification ids. */
            ids: string | string[];
            is_seen: boolean;
        };
        /** @description NOTE(W2): the notification routes write the compatibility `{"ok": false, "error": ...}` envelope that shipped clients parse on every failure, including "Notification is not found", which answers 400 rather than 404 (internal/api/v2/notifications/api.go:479-491). */
        NotificationErrorResponse: {
            error: string;
            ok: boolean;
        };
        /** @description `total` alone with `only_total=true`; `total` and `rows` otherwise. With `changes_since` (ADR-0025 WP6) `tombstones`, `next_cursor` and `has_more` are added and `total` counts all of the caller's notifications. NOTE(W2): internal/api/v2/notifications/api.go:202 and :561. */
        NotificationListing: {
            /** @description Delta mode only. See ConversationListing.has_more. */
            has_more?: boolean;
            /** @description Delta mode only. See ConversationListing.next_cursor. */
            next_cursor?: string;
            rows?: components["schemas"]["Notification"][];
            /** @description Delta mode only. Notifications deleted since the cursor. */
            tombstones?: components["schemas"]["SyncTombstone"][];
            /** Format: int64 */
            total: number;
        };
        ObjectSummary: {
            etag: string;
            key: string;
            media_type: string;
            /** Format: date-time */
            modified_at: string;
            /** Format: int64 */
            size_bytes: number;
        };
        /** @description NOTE(W2): `{"ok": true}` acknowledgements — SetDefaultVersion (internal/api/v2/applications/handler.go:981), BatchReplaceVersion (:994), UpdateAttachmentStorage (internal/api/v2/eliteacore/handler.go:1783), UpdateIcon (:1860), BatchUpdateEntitySettings (internal/api/v2/conversations/handler.go:675), and social/handler.go's UpdateAuthor (:133, 166), Like (:271, plus the no-op shortcuts at :253, 258), Unlike (:304, plus :288, 293), Pin (:324, plus :315), and Unpin (:344, plus :335). */
        OkResponse: {
            ok: boolean;
        };
        /** @description The output contract of an agent version or of a pipeline LLM node (ADR-0043 decision 2). The worker sends a JSON Schema to the model provider as its response format where the provider takes one, validates the final answer, retries once with the validation error as feedback, and ends the run with OUTPUT_CONTRACT_VIOLATION when the second answer fails too. Set exactly the one field that the type names. */
        OutputContract: {
            /**
             * @description format only.
             * @enum {string}
             */
            format?: "json" | "markdown" | "csv";
            /** @description regex only. An RE2 expression that must match the whole answer (no back references or look-around). */
            pattern?: string;
            /** @description json_schema only. A JSON Schema (draft 2020-12 unless it names another draft) of at most 32 KiB and 32 levels of nesting. Only local references (#/...) are allowed. */
            schema?: {
                [key: string]: unknown;
            };
            /** @enum {string} */
            type: "json_schema" | "regex" | "format";
        };
        /** @description The 422 of a save whose output contract is not valid (OUTPUT_CONTRACT_INVALID). */
        OutputContractRefusal: {
            /** @enum {string} */
            code: "OUTPUT_CONTRACT_INVALID";
            error: string;
            /** @description The pipeline LLM node of the refused contract; absent for an agent. */
            node_id?: string;
            /** @enum {string} */
            reason: "shape" | "schema_too_large" | "schema_invalid" | "pattern_too_long" | "pattern_invalid" | "format_unknown" | "structured_output" | "pipeline_contract_on_node";
        };
        /** @description A project member. NOTE(W2): internal/api/v2/conversations/candidates.go:40 (`ParticipantCandidate`). */
        ParticipantCandidate: {
            already_participant: boolean;
            email?: string;
            name: string;
            /**
             * Format: uuid
             * @description The USER id — `entity_meta.id` of a user participant and a `user_ids` mention entry.
             */
            user_id: string;
        };
        /** @description One page of participant candidates. NOTE(W2): internal/api/v2/conversations/candidates.go:75 (`participantCandidatesPage`). */
        ParticipantCandidatesPage: {
            has_more: boolean;
            /** @description Pass as `cursor` for the next page; null on the last page. */
            next_cursor: string | null;
            rows: components["schemas"]["ParticipantCandidate"][];
        };
        /** @description NOTE(W2): defaultPermissions(), internal/api/v2/eliteacore/handler.go:3003-3018 — static list, enabled always true; empty array when the request carries no user identity. */
        Permission: {
            enabled: boolean;
            name: string;
        };
        /** @description The body of pinConversationSkill: either `skill_id` alone, or `listing_id` with `listing_version_id`. Any other key, or both forms, answers 400. */
        PinConversationSkillRequest: {
            /** Format: uuid */
            listing_id?: string;
            /** Format: uuid */
            listing_version_id?: string;
            /** Format: uuid */
            skill_id?: string;
        };
        PipelineSettings: {
            [key: string]: unknown;
        };
        PredictLLMUnavailableResponse: {
            /** @description Always llm_gateway_not_configured. A machine-readable code distinct from any upstream failure, so an operator can tell an unconfigured deployment from a broken one. */
            code: string;
            /** @description Human-readable message naming the missing configuration. */
            error: string;
        };
        /** @description NOTE(W2): internal/api/v2/projects/handler.go — the Group struct. */
        ProjectGroup: {
            /** Format: uuid */
            id: string;
            name: string;
        };
        /** @description NOTE(W2): the exact object internal/api/v2/eliteacore/handler.go's normalizeProjectIconMeta produces — the two keys `name` and `url`, each of which may be null, and NO other key survives the write. A null `icon_meta` means the project has no icon. */
        ProjectIconMeta: {
            /** @description The stored file name, or null. */
            name?: string | null;
            /** @description The stored URL, or null. Nothing here invents one. */
            url?: string | null;
        } | null;
        /** @description NOTE(W2): two producers write this body. The three group writes return it from internal/api/v2/projects/groups.go:295-330. The project listing returns an array of it from internal/api/v2/projects/handler.go:134-143 (the Project struct) assembled at :226-251. Both mirror the reference's ProjectListModel, so a client re-renders the group chips without re-fetching. The struct has no `status`, `description` or `role` field: handler_test.go:145-150 pins the eight-key golden body and fails on a non-baseline key. */
        ProjectWithGroups: {
            create_success: boolean;
            groups: components["schemas"]["ProjectGroup"][];
            /** Format: uuid */
            id: string;
            keycloak_groups: {
                [key: string]: unknown;
            };
            name: string;
            /** Format: uuid */
            owner_id: string;
            plugins: string[];
            suspended: boolean;
        };
        /** @description NOTE(W2): publicApplicationDetail response, internal/api/v2/eliteacore/handler.go:1477-1483. */
        PublicApplicationDetail: {
            description: string;
            /** Format: uuid */
            id: string;
            name: string;
            version_details: components["schemas"]["ApplicationVersionDetail"];
        };
        /** @description NOTE(W2): internal/api/v2/eliteacore/handler.go:1316. */
        PublicApplicationList: {
            rows: components["schemas"]["PublicApplicationSummary"][];
            total: number;
        };
        /** @description NOTE(W2): internal/api/v2/eliteacore/public_applications.go — PublicApplications. */
        PublicApplicationSummary: {
            agent_type: string;
            description: string;
            /** Format: uuid */
            id: string;
            /** @description Whether the CALLER has liked this application. Always false when the request carries no user identity. */
            is_liked: boolean;
            /** @description How many people have liked this application, counted over the public project's social_likes rows for entity `application`. */
            likes: number;
            meta: components["schemas"]["VersionMeta"] | null;
            name: string;
            /**
             * Format: uuid
             * @description Always the public project id.
             */
            project_id: string;
            /** @description Tags of the published version. Empty when the version has none; never null. */
            tags: components["schemas"]["PublicApplicationTag"][];
            /** Format: uuid */
            version_id: string;
            version_name: string;
        };
        /** @description One tag of the published version, as the catalogue row carries it (internal/api/v2/eliteacore/public_applications.go). Only the id and the name are aggregated — the tag's `data` jsonb is not read here. */
        PublicApplicationTag: {
            /** Format: uuid */
            id: string;
            name: string;
        };
        /** @description NOTE(W2): internal/api/v2/eliteacore/handler.go:1729-1734. The limit/days query params are accepted but not read by the handler. */
        RecommendationsResponse: {
            applications: {
                description: string;
                /** Format: uuid */
                id: string;
                likes: number;
                name: string;
            }[];
            total: number;
        };
        /** @description The 422 of an agent save whose meta.run_caps raises a platform cap (RUN_CAP_ABOVE_TIER) or is not a valid cap (RUN_CAP_INVALID). */
        RunCapRefusal: {
            /** @description The refused key of meta.run_caps. */
            cap: string;
            /** @enum {string} */
            code: "RUN_CAP_ABOVE_TIER" | "RUN_CAP_INVALID";
            error: string;
            /** @description The value the save asked for. */
            requested?: number;
            /** @description The agent's risk tier, one of low, medium, high, critical (RUN_CAP_ABOVE_TIER only). */
            tier?: string;
            /** @description The platform's cap at that tier. */
            tier_cap?: number;
        };
        /** @description One guardrail's effect on a run, merged over the run's LLM requests. It never holds the inspected text or the matched value. */
        RunGuardrailNotice: {
            /** @description The detector's configured action, `block`, `mask`, `flag` or `warn`. */
            action: string;
            detector: string;
            /** Format: date-time */
            first_seen_at: string;
            /** @description The name of the guardrail governance entry. */
            guardrail: string;
            /** @description What happened: `blocked` (the request or the answer was refused), `redacted` (a match was masked), `warned` (a warn guardrail found a match and changed nothing) or `unavailable` (a guardrail with fail mode closed could not run, so the request was refused). */
            kind: string;
            /** @description The finding labels, for example `email`. Never a value. */
            labels: string[];
            /**
             * Format: int32
             * @description The number of the run's LLM requests the notice covers.
             */
            requests: number;
            /** @description `input` (the request to the model) or `output` (the answer). */
            stage: string;
        };
        RunGuardrailNotices: {
            /** @description Client contract 1.72 (ADR-0058 decision 10). The typed notices of the run's refusals, at most 16. Absent from a server before it; a client then shows `notices` as before. */
            blocked_notices?: components["schemas"]["BlockedNotice"][];
            notices: components["schemas"]["RunGuardrailNotice"][];
            run_id: string;
        };
        /**
         * @description Who the signal is about (ADR-0058 decision 3). A person (type user or principal) is named by a subject surrogate, never by a user id or an e-mail address; these routes return the surrogate as stored and never resolve it.
         * @example {
         *       "type": "user",
         *       "id": "3f2b8c1e-5a7d-4e2f-9b1c-6d0e4a8f2c31",
         *       "role": "affected"
         *     }
         */
        SecuritySignalActor: {
            /** @description A subject surrogate for a person, an agent id, or a system reference. */
            id: string;
            /** @description subject (the actor did the thing) or affected (the actor's run met the thing). An affected actor is never the source of the signal. */
            role: string;
            /** @description One of user, principal, agent, system, unknown. */
            type: string;
        };
        /**
         * @description The run, the conversation and the trace of the signal, for the evidence link.
         * @example {
         *       "execution_id": "6a1d2c3b-7e8f-4a5b-9c0d-1e2f3a4b5c6d",
         *       "conversation_id": "0b9c8d7e-6f5a-4b3c-8d2e-1f0a9b8c7d6e",
         *       "trace_id": "4bf92f3577b34da6a3ce929d0e0e4736"
         *     }
         */
        SecuritySignalCorrelation: {
            /** Format: uuid */
            conversation_id: string | null;
            /** @description The run (execution) id. */
            execution_id: string | null;
            /** @description The W3C trace id of the request that raised the signal. */
            trace_id: string | null;
        };
        /**
         * @description One stored security signal: the list's fields, the signal object of the envelope as stored (its detector, provenance, locator and evidence digests), and the contributing signals of a derived signal.
         * @example {
         *       "signal_id": "5c6d7e8f-9a0b-4c1d-8e2f-3a4b5c6d7e8f",
         *       "project_id": "254d24d7-d582-43db-8eba-218657890e39",
         *       "time": "2026-12-07T09:45:00.000000Z",
         *       "recorded_at": "2026-12-07T09:45:00.081342Z",
         *       "type": "derived.prompt_attack_burst",
         *       "category": "derived",
         *       "severity": "high",
         *       "confidence": null,
         *       "disposition": null,
         *       "origin": "server",
         *       "actor": {
         *         "type": "user",
         *         "id": "3f2b8c1e-5a7d-4e2f-9b1c-6d0e4a8f2c31",
         *         "role": "subject"
         *       },
         *       "target": null,
         *       "count": 3,
         *       "floor": false,
         *       "derived": true,
         *       "correlation": {
         *         "execution_id": null,
         *         "conversation_id": null,
         *         "trace_id": null
         *       },
         *       "triage_state": "new",
         *       "signal": {
         *         "type": "derived.prompt_attack_burst",
         *         "taxonomy_version": "1.10.0",
         *         "category": "derived",
         *         "severity": "high",
         *         "count": 3,
         *         "first_seen": "2026-12-07T09:41:12.204518Z",
         *         "last_seen": "2026-12-07T09:44:51.902114Z",
         *         "folded": [
         *           "9d4c2b1a-8e7f-4d6c-b5a4-3c2d1e0f9a8b",
         *           "2b3c4d5e-6f7a-4b8c-9d0e-1f2a3b4c5d6e",
         *           "7e8f9a0b-1c2d-4e3f-8a4b-5c6d7e8f9a0b"
         *         ],
         *         "origin": "server"
         *       },
         *       "contributing_signal_ids": [
         *         "9d4c2b1a-8e7f-4d6c-b5a4-3c2d1e0f9a8b",
         *         "2b3c4d5e-6f7a-4b8c-9d0e-1f2a3b4c5d6e",
         *         "7e8f9a0b-1c2d-4e3f-8a4b-5c6d7e8f9a0b"
         *       ]
         *     }
         */
        SecuritySignalDetail: {
            actor: components["schemas"]["SecuritySignalActor"];
            category: string;
            confidence: string | null;
            /** @description The event ids of the signals that made a derived signal fire (at most 20); empty for any other signal. */
            contributing_signal_ids: string[];
            correlation: components["schemas"]["SecuritySignalCorrelation"];
            /** Format: int64 */
            count: number;
            derived: boolean;
            disposition: string | null;
            floor: boolean;
            origin: string;
            /**
             * Format: uuid
             * @description The project that owns the signal; null is the platform partition.
             */
            project_id: string | null;
            /** Format: date-time */
            recorded_at: string;
            severity: string;
            signal: components["schemas"]["SecuritySignalEnvelope"];
            /** Format: uuid */
            signal_id: string;
            target: components["schemas"]["SecuritySignalTarget"] | null;
            /** Format: date-time */
            time: string;
            /** @enum {string} */
            triage_state: "new" | "acknowledged" | "resolved" | "false_positive";
            type: string;
        };
        SecuritySignalDetector: {
            component: string;
            name: string;
            type: string;
        };
        SecuritySignalEndpoint: {
            svc_name?: string;
        };
        /** @description The signal object of the elitea.audit.v1 envelope as the ledger chained it (ADR-0058 decision 1). It holds no content and no user id. */
        SecuritySignalEnvelope: {
            /** @description The route template or operation a refused call named. */
            api?: string;
            attribution?: string;
            category: string;
            /** @description low, medium or high; absent for a signal with no detector. */
            confidence?: string;
            /** Format: int64 */
            count?: number;
            dedup_key?: string;
            default_severity?: string;
            detector?: components["schemas"]["SecuritySignalDetector"];
            disposition?: string;
            evidence?: components["schemas"]["SecuritySignalEvidence"];
            first_seen?: string;
            /** @description The folded event, run and conversation ids; for a derived signal, its contributing event ids. */
            folded?: string[];
            labels?: string[];
            last_seen?: string;
            locator?: components["schemas"]["SecuritySignalLocator"];
            /** @description server, client or client_attested. */
            origin?: string;
            provenance?: components["schemas"]["SecuritySignalProvenance"];
            /** @description One of info, low, medium, high, critical. */
            severity: string;
            src_endpoint?: components["schemas"]["SecuritySignalEndpoint"];
            taxonomy_version: string;
            type: string;
        };
        SecuritySignalEvidence: {
            digest?: string;
            /** @description An evidence reference to the signal's run step, a signed token that expires. On a signal detail (the central and the project route) it is set only when the caller holds runs.evidence.read on that route's surface (the administration mode on the central route, the signal's project on the project route) and the signal names a run step with content stored or expired; otherwise it is absent, and a stored one is never passed through. It is read with the evidence reference resolve route of the same surface, which also requires runs.evidence.read (and, centrally, a reason). It is a capability: a client sends it in a request body only, and never shows, logs or puts it in an address. Client contract 1.122 (ADR-0058 E5.4b, issue 2669). */
            ref?: string;
        };
        /** @description The content-free locator of a matched span. */
        SecuritySignalLocator: {
            byte_end?: number;
            byte_start?: number;
            part_index?: number;
            step_ref?: string;
        };
        /** @description Where the content of the signal came from. author is a subject surrogate; digest a keyed digest. */
        SecuritySignalProvenance: {
            /** @description A subject surrogate. */
            author?: string;
            /** @description A client stated the provenance; it is not resolved. */
            claimed?: boolean;
            digest?: string;
            document_id?: string;
            kind: string;
            mcp_server?: string;
            /** @description The content was the actor's own. */
            self_supplied?: boolean;
            toolkit?: string;
            url_host?: string;
        };
        /**
         * @description What the signal is about. A person target is named by a subject surrogate.
         * @example {
         *       "type": "application",
         *       "id": "66c32f2a-cf41-4b52-9e60-419965a1015e",
         *       "release_id": "00000000-0000-4000-8000-006000000012"
         *     }
         */
        SecuritySignalTarget: {
            /** @description The agent id (a GUID) for a type of application, and an opaque subject surrogate for a user (so not a uuid format). */
            id?: string;
            /**
             * Format: uuid
             * @description The agent release.
             */
            release_id?: string;
            /** @description The target kind, for example application (an agent) or user. */
            type?: string;
        };
        /** @description Opaque selected-tools blob (object or null) — see marker. */
        SelectedTools: unknown;
        /** @description NOTE(W2): `config` is never populated in responses, `is_default` (the boolean property, unrelated to `default_version_id`) is always false, `type` is always the literal "skill", and `updated_at` is always the zero sentinel "0001-01-01T00:00:00Z" — the skills table itself has no updated_at/is_default columns (migrations/001_initial.sql). instructions/tags/versions/ version_details/default_version_id, in contrast, DO round-trip. */
        Skill: {
            /**
             * @description Client contract 1.134 (issue 3895). The skill's `argument-hint` frontmatter, shown beside the skill in the chat skill menus: what to write after `~name`. One line (whitespace collapsed); a hint longer than 256 characters, or one that is not a string, is left out. Set on the same rows as user_invocable; absent when the skill has no hint.
             * @example [file] [focus]
             */
            argument_hint?: string;
            config?: {
                [key: string]: unknown;
            };
            /** Format: date-time */
            created_at: string;
            /**
             * Format: uuid
             * @description skills.meta.default_version_id (issue 874), mirroring applications.meta.default_version_id. The version a NEW attachment proposes. Does NOT change which version an EXISTING agent attachment resolves at chat time — that stays keyed off entity_skill_mapping.skill_version_id, fixed at attach time.
             */
            default_version_id?: string;
            description?: string;
            /** Format: uuid */
            id: string;
            /** @description The CURRENT version's instructions — `base`'s, unless the request named another version (getSkillVersion, updateSkillVersion) — also available at version_details.instructions. */
            instructions?: string;
            is_default: boolean;
            name: string;
            /** Format: uuid */
            project_id: string;
            /** @description The current version's tags (also available at version_details.tags). */
            tags?: string[];
            /** @description What this project trusts of the skill's current base text (client contract 1.63, ADR-0051 amendment 1, A1.6), so a list shows the Untrusted badge without one getSkillTrust call per row. Absent when the skill has no base version. */
            trust?: components["schemas"]["SkillTrustState"];
            type: string;
            /** Format: date-time */
            updated_at: string;
            /**
             * @description Client contract 1.134 (issue 3895). False when the skill's frontmatter says `user-invocable: false`: the chat skill menus (the `~` and `/skill` picker and the + menu's Skills) do not offer it, and the model can still use it. Read from the base version on listSkills and from the current version on getSkill and getSkillVersion; on listApplicationSkills, from the attached version. A missing frontmatter key, or a value that is not a boolean, is true. Absent (another operation, or a server before 1.134) means true.
             * @example true
             */
            user_invocable?: boolean;
            /** @description The CURRENT version (see `instructions`), not always versions[0]. */
            version_details?: components["schemas"]["SkillVersion"];
            /** @description EVERY version of the skill (issue 874), `base` first — not just `base`, as before issue 874. getSkill/getSkillVersion both carry the full set; there is no separate list-versions endpoint. */
            versions?: components["schemas"]["SkillVersion"][];
        };
        /** @description Returned whole by List (internal/api/v2/skills/handler.go). Pagination comes from ?page/?page_size; ?query does an ILIKE search over name/description, and ?sort_by (name|created_at)/?sort_order (asc|desc) drive ORDER BY (repos/skills.go List — sort_by is whitelisted, never interpolated raw). */
        SkillsList: {
            items: components["schemas"]["Skill"][];
            page: number;
            page_size: number;
            total: number;
            total_pages: number;
        };
        /** @description The short form of SkillTrustStatus a skill list row and a skill read carry (client contract 1.63): whether the skill is foreign and what the project trusts of its current base text. */
        SkillTrustState: {
            /** @description True when the skill was written in another project. */
            foreign: boolean;
            /** Format: uuid */
            publisher_project_id?: string;
            /** @description True when `state` is `trusted` because an administrator trusts the publisher project (client contract 1.64), not because this project reviewed the text. Absent otherwise. */
            publisher_trusted?: boolean;
            /** @description `not_required` (not foreign), `trusted` or `untrusted`. */
            state: string;
        };
        /** @description A skill's content: the instructions an agent follows plus its topical tags. Persisted in skill_versions/skill_version_tag_association (repos/skills.go). Since issue 874 one skill_versions row is no longer the whole story — see Skill.versions. */
        SkillVersion: {
            /** Format: date-time */
            created_at?: string;
            /** Format: uuid */
            id?: string;
            instructions: string;
            /** @description Whether this is the version named by Skill.default_version_id — the version a NEW attachment proposes. Does not affect which version an EXISTING agent attachment resolves at chat time; see Skill.default_version_id. */
            is_default?: boolean;
            /** @description "base" is the always-present working copy every skill has had since creation, and is reserved — it cannot be deleted or reused as a NAMED version's name. Since issue 874 a skill may carry additional named versions alongside it, created by createSkillVersion. */
            name: string;
            /**
             * Format: uuid
             * @description The version this one was cloned from (createSkillVersion) or restored from (restoreSkillVersion). Absent when the row has no recorded ancestor.
             */
            parent_version_id?: string;
            /** @description "draft" or "published" (#249). A published version is frozen: updateSkillVersion and deleteSkillVersion both refuse it with 409, mirroring application_versions' own guard. */
            status?: string;
            tags: string[];
        };
        /** @description NOTE(W2): AuthorResponse struct (internal/api/v2/social/handler.go:41-49), served by GetAuthor (:51-123). All string fields except personalization are present with a `""` fallback on both the "row found" and "no row / query error" paths (:98-121) — the query error path is a swallowed fallback, always 200, never surfaced as an error. */
        SocialAuthorProfile: {
            avatar: string;
            default_context_management?: components["schemas"]["MemoryContextManagement"];
            default_summarization?: components["schemas"]["MemorySummarization"];
            description: string;
            email: string;
            /**
             * Format: uuid
             * @description NOTE(W2): scanned from su.user_id (social/handler.go:88) but unconditionally overwritten with intToStr(0) at :114, then replaced with the auth-context user.ID at :118-120 whenever it reads "0" or "" — which it always does. Bug-for-bug: this field is ALWAYS auth.User.ID, never the DB row's su.user_id.
             */
            id: string;
            name: string;
            /**
             * Format: uuid
             * @description The caller's personal project; null until it is provisioned (the web app then goes to onboarding).
             */
            personal_project_id: string | null;
            /** @description Arbitrary user-defined personalization payload. */
            personalization?: unknown;
            /** @description The caller's own federated identity references, exactly as public.auth_core__user_provider.provider_ref stores them (`oidc:<sub>`, `saml:<nameid>`, or a bare subject the legacy runtime wrote). An operator copies one of these into the deployment's `identity.initial_global_admins` to make a global administrator, which previously needed a SELECT against the production database. Absent when the account holds none: a Form password login creates no provider row. Never another user's — the read is keyed on the authenticated principal's own user id. */
            provider_refs?: string[];
        };
        StaticPipelineContinuationBody: components["schemas"]["StaticPipelineRootContinuation"] | components["schemas"]["StaticPipelineToolsContinuation"];
        StaticPipelineContinuationReceipt: {
            command_id: string;
            created: boolean;
            events_url: string;
            execution_id: string;
            /** Format: uuid */
            response_message_id: string;
            task_id: string;
        };
        StaticPipelineLeafDecision: {
            /** @enum {string} */
            action: "continue";
            child_thread_id: string;
            pause_id: string;
            tool_call_id: string;
            value: string;
        };
        /** @description Continue the original before/after occurrence. Main resolves its frozen checkpoint and version; the browser supplies neither. */
        StaticPipelineRootContinuation: {
            /** Format: uuid */
            message_id: string;
            static_pause_id: string;
            thread_id?: string;
            user_input: string;
        };
        /** @description Continue only selected original saved-pipeline leaves. Main atomically retains every unselected occurrence. */
        StaticPipelineToolsContinuation: {
            /** Format: uuid */
            message_id: string;
            static_decisions: components["schemas"]["StaticPipelineLeafDecision"][];
            thread_id?: string;
        };
        /** @description A refused steering call. `error` is a machine code (`steering_invalid`, `idempotency_key_required`, `turn_not_running`, `steering_not_supported`, `steering_queue_full`, `idempotency_conflict`, `steering_not_found`, `steering_not_pending`, `rate_limited`) or, for 401/403/502, a message. `retry_after_ms` is set on a 429 `rate_limited` only: the wait before the next try, in milliseconds. NOTE(W2): internal/api/v2/agentexecution/steering.go:350 (`writeSteeringError`). */
        SteeringError: {
            error: string;
            message?: string;
            /** Format: int64 */
            retry_after_ms?: number;
        };
        /** @description One steering message of a running turn (client contract 1.27). NOTE(W2): internal/api/v2/agentexecution/steering.go:303 (`steeringView`). */
        SteeringMessage: {
            /**
             * Format: uuid
             * @description The user who queued it.
             */
            author_id: string;
            content: string;
            /** Format: date-time */
            created_at: string;
            /** Format: uuid */
            id: string;
            /** Format: date-time */
            injected_at: string | null;
            /**
             * Format: uuid
             * @description The conversation message that holds the text, once injected.
             */
            message_id: string | null;
            /**
             * Format: int64
             * @description The server's queue position. Order the messages of an answer by it (ascending): the worker injects them in this order, and a message carried over from an older answer has a lower value than the newer turn's own messages. Not a count: values have gaps.
             */
            queue_order: number;
            /** Format: uuid */
            response_message_id: string;
            /**
             * Format: int32
             * @description Starts at 1 and advances with every edit.
             */
            revision: number;
            /** @description One of `pending` (waits for the next safe point), `injected` (the model read it; `message_id` names the conversation message), `removed` (the author removed it) and `turn_ended` (the turn ended first; it waits for the hand-off) and `handed_off` (final: a client or the server took it as the next turn's message). A client treats an unknown value as `pending`. */
            state: string;
            /** @description Optional child subagent call or agent id targeted by this message, or null for the root agent. */
            target_call_id?: string | null;
            /** Format: date-time */
            updated_at: string;
        };
        /** @description The steering messages of one turn, oldest first. NOTE(W2): internal/api/v2/agentexecution/steering.go:175 (`list`). */
        SteeringMessageList: {
            items: components["schemas"]["SteeringMessage"][];
        };
        /** @description The text of a steering message. NOTE(W2): internal/api/v2/agentexecution/steering.go:127 (`decodeSteeringBody`). */
        SteeringMessageRequest: {
            /** @description The message, at most 16 KiB of UTF-8 and not only white space. */
            content: string;
            /** @description Optional running non-pipeline child subagent call or agent id to steer mid-flight. */
            target_call_id?: string | null;
        };
        /** @description Client contract 1.48 (ADR-0050 decision 4), nesting 1.50 (issue 1872). A temporary sub-agent a cloud run started with `spawn_agent`, as the answer keeps it (`metadata.subagents_v1`). Untrusted text: render it as plain text. */
        SubAgentLane: {
            agent_id: string;
            /** @description The profile's avatar key (`default:<name>`); display only. */
            avatar?: string;
            /** @description Client contract 1.50. This lane's own sub-agents (one level deeper), folded here by Main from their own rows; absent or empty for a lane with no nested children. Each item is a `SubAgentLaneChild`, which may carry its own `children` of the same shape, down to depth 6 (a reader must not assume a fixed depth). */
            children?: components["schemas"]["SubAgentLaneChild"][];
            /**
             * @description Client contract 1.50. 1 for a child of the run's agent, 2 through 6 for a sub-agent nested under another (agents.subagents_max_depth allows 1 through 6). Absent reads as 1 (an older answer).
             * @enum {integer}
             */
            depth?: 1 | 2 | 3 | 4 | 5 | 6;
            /** @description The profile's display name; absent when the spawn named none. */
            display_name?: string;
            /** @description Why it stopped short (`subagent_failed`, `subagent_cancelled`, ...). */
            error?: string;
            input_tokens?: number;
            items: components["schemas"]["SubAgentLaneItem"][];
            label?: string;
            ordinal: number;
            output_tokens?: number;
            /** @description Client contract 1.50. The `agent_id` of the sub-agent that started this one; present at depths 2 through 6. Render nested: this lane appears under its parent's `children`, not at the top level of `metadata.subagents_v1`. */
            parent_agent_id?: string;
            /** @description The `tool_run_id` of the `spawn_agent` call that started it. */
            parent_call_id: string;
            /** @description Its final text (or the text it had when it stopped). */
            result?: string;
            /**
             * @description `running` on a lane whose answer is still streaming; a settled answer's children are settled (a child the run's end stopped is `cancelled`).
             * @enum {string}
             */
            status: "running" | "completed" | "failed" | "budget_exhausted" | "cancelled";
            steps?: number;
        };
        /** @description Client contract 1.50 (issue 1872). A nested sub-agent lane (depth 2 through 6) under its parent's `children`: a `SubAgentLane` whose own `children`, when any, are further `SubAgentLaneChild` lanes. */
        SubAgentLaneChild: {
            agent_id: string;
            /** @description The profile's avatar key (`default:<name>`); display only. */
            avatar?: string;
            /**
             * @description Client contract 1.50. 1 for a child of the run's agent, 2 through 6 for a sub-agent nested under another (agents.subagents_max_depth allows 1 through 6). Absent reads as 1 (an older answer).
             * @enum {integer}
             */
            depth?: 1 | 2 | 3 | 4 | 5 | 6;
            /** @description The profile's display name; absent when the spawn named none. */
            display_name?: string;
            /** @description Why it stopped short (`subagent_failed`, `subagent_cancelled`, ...). */
            error?: string;
            input_tokens?: number;
            items: components["schemas"]["SubAgentLaneItem"][];
            label?: string;
            ordinal: number;
            output_tokens?: number;
            /** @description Client contract 1.50. The `agent_id` of the sub-agent that started this one; present at depths 2 through 6. Render nested: this lane appears under its parent's `children`, not at the top level of `metadata.subagents_v1`. */
            parent_agent_id?: string;
            /** @description The `tool_run_id` of the `spawn_agent` call that started it. */
            parent_call_id: string;
            /** @description Its final text (or the text it had when it stopped). */
            result?: string;
            /**
             * @description `running` on a lane whose answer is still streaming; a settled answer's children are settled (a child the run's end stopped is `cancelled`).
             * @enum {string}
             */
            status: "running" | "completed" | "failed" | "budget_exhausted" | "cancelled";
            steps?: number;
        };
        /** @description Client contract 1.48. One of a sub-agent's own tool calls (`tool`) or one of its texts (`text`). Untrusted text: render it as plain text. */
        SubAgentLaneItem: {
            /** @description The call's arguments as one short line, secrets masked. */
            args_summary?: string;
            /** @description The child's own call id (`tool`). */
            call_id?: string;
            /** @description Set once the call returned; false when it failed. */
            ok?: boolean;
            /** @description The first characters of the call's result or error. */
            summary?: string;
            text?: string;
            tool?: string;
            /** @enum {string} */
            type: "tool" | "text";
        };
        /** @description A refused `changes_since` request (ADR-0025 WP6). `error` is `invalid_sync_cursor` (400: the cursor does not decode, or was issued for another list, scope or filter), `invalid_limit` (400) or `sync_cursor_expired` (410: the cursor is older than the tombstone retention, 97 days; resync with `changes_since=0`). NOTE(W2): internal/application/changesync/changesync.go (`ErrorBody`). */
        SyncCursorError: {
            error: string;
            message: string;
        };
        /** @description One removal in a `changes_since` delta (ADR-0025 WP6). NOTE(W2): internal/application/changesync/changesync.go (`Tombstone`). */
        SyncTombstone: {
            /** Format: date-time */
            deleted_at: string;
            /**
             * Format: uuid
             * @description The id of the removed conversation, message (its message group) or notification.
             */
            id: string;
            /** @enum {string} */
            reason: "deleted" | "access_lost";
        };
        /** @description NOTE(W2): ListToolkits row (internal/api/v2/toolkits/handler.go:811-860). id/type/name are `elitea_tools` columns (internal/infra/db/migrations/001_initial.sql:177-179); description is COALESCE'd to `''` (never null, handler.go:822). created_at and author_id match the migration's `created_at TIMESTAMP NOT NULL` / `author_id INTEGER NOT NULL` (migration :182-183). The listing query intentionally selects only those migrated columns. */
        ToolkitInstance: {
            /** Format: uuid */
            author_id: string;
            /** Format: date-time */
            created_at: string;
            description: string;
            /** @description Client contract 2.8. True when the toolkit is switched out of the chat's Auto-discovery; an MCP toolkit is, until an editor switches it on. Read-only here: a save of the toolkit keeps the stored value; setToolkitDiscovery writes it. */
            readonly discovery_off?: boolean;
            /** @description Client contract 2.9. True when the description does not say what the toolkit does (empty, under 20 characters, the name again, or placeholder words). A chat's Auto-discovery then names its tools instead. */
            readonly discovery_weak_description?: boolean;
            /** Format: uuid */
            id: string;
            meta: {
                [key: string]: unknown;
            };
            name: string;
            settings: {
                [key: string]: unknown;
            };
            type: string;
        };
        /** @description NOTE(W2): `{rows, total}` envelope (internal/api/v2/toolkits/handler.go:526-534). Repository failures are returned as a safe 500 error rather than an indistinguishable empty successful listing. */
        ToolkitInstanceListResponse: {
            rows: components["schemas"]["ToolkitInstance"][];
            total: number;
        };
        /** @description Opaque tool/toolkit settings blob — see marker. */
        ToolSettings: unknown;
        /** @description Client contract 1.30. The chain limits. An absent value takes the platform default; a value above the platform maximum answers 422 `unattended_grant_refused` (reason `over_maximum`). A continuation's limits are the chain's stored ones. */
        UnattendedChainLimits: {
            /**
             * Format: int64
             * @description How long the chain may run after its first turn.
             */
            deadline_seconds?: number;
            /**
             * Format: int64
             * @description The most continuations of the chain.
             */
            max_continuations?: number;
            /**
             * Format: double
             * @description The most the chain spends, in USD. 0 means no limit when the platform has none.
             */
            max_spend?: number;
        };
        /** @description The body of updateConversation. Every key is optional and only the keys present are written; a native client renames with `name` alone. NOTE(W2): internal/api/v2/conversations/handler.go (`Update`, `conversationNameFromBody`) reads these keys and ignores any other. */
        UpdateConversationRequest: {
            /**
             * Format: uuid
             * @description One of the caller's own folders; `null` takes it out of its folder.
             */
            folder_id?: string | null;
            instructions?: string;
            /** @description `false` publishes the conversation in its project. Making a public conversation private is the author's alone. */
            is_private?: boolean;
            /** @description Replaces the whole settings document when present, except `internal_tools`: a document without that key keeps the stored list (client contract 1.15). To change the list alone, use updateConversationInternalTools. */
            meta?: {
                [key: string]: unknown;
            };
            /** @description The new title, trimmed; 1 to 128 characters after trimming, no control characters. `null` does not rename. */
            name?: string | null;
        };
        /** @description A conversation as updateConversation answers it. NOTE(W2): internal/infra/db/repos/conversations.go:685 (`Update`) fills these from the UPDATE's RETURNING row. Any other key it carries (a `message_count` of 0, which is not counted here) is not part of the answer's meaning. */
        UpdatedConversation: {
            /** Format: date-time */
            created_at: string;
            /** Format: uuid */
            created_by: string;
            /** Format: uuid */
            folder_id?: string | null;
            /** Format: uuid */
            id: string;
            instructions?: string;
            is_private: boolean;
            meta?: {
                [key: string]: unknown;
            };
            name: string;
            /** Format: uuid */
            project_id: string;
            /** Format: date-time */
            updated_at: string;
        };
        UsageDailyEntry: {
            /**
             * Format: int64
             * @description Billed requests, model calls and metered tool operations together.
             */
            api_requests: number;
            /** Format: int64 */
            completion_tokens: number;
            /**
             * Format: date
             * @description The UTC calendar day, the zone billing periods are computed in.
             */
            date: string;
            /** Format: int64 */
            prompt_tokens: number;
            /**
             * Format: int64
             * @description The part of completion_tokens the providers reported as reasoning (ADR-0038 decision 5). A subset, not an addition. 0 for a request whose provider reports none, and for a request billed before shared migration 0225.
             * @example 600
             */
            reasoning_tokens?: number;
            /**
             * @description USD for the day. REMOVED for a caller who may not see amounts, like
             *     every other money field.
             */
            spend?: number | null;
            /** Format: int64 */
            total_tokens: number;
        };
        /**
         * @description The per-model, per-day and per-token views, from the per-request usage
         *     ledger (issue #320). Before that ledger existed the platform kept one
         *     accumulated figure per scope and period, and these views could not be
         *     populated at all.
         *
         *     Every field except `usage_events_available` is ABSENT when the ledger
         *     holds no row for the scope in this period. Read the flag first.
         */
        UsageDimensions: {
            /**
             * Format: int64
             * @description Billed requests in the period, model calls and metered tool operations together.
             */
            api_requests?: number;
            /** Format: int64 */
            completion_tokens?: number;
            /**
             * @description One entry per day that had at least one call. Days with no calls are
             *     omitted rather than zero-filled: the period runs to the end of the
             *     calendar month, and a zero for a day nobody could have used yet is a
             *     claim about the future.
             */
            daily?: components["schemas"]["UsageDailyEntry"][];
            /** @description One entry per (provider, model) billed in the period, ordered by spend. */
            models?: components["schemas"]["UsageModelEntry"][];
            /**
             * Format: int64
             * @description Provider-reported prompt tokens for the period. Never estimated.
             */
            prompt_tokens?: number;
            /**
             * Format: int64
             * @description The part of completion_tokens the providers reported as reasoning (ADR-0038 decision 5). A subset, not an addition. 0 for a request whose provider reports none, and for a request billed before shared migration 0225.
             * @example 600
             */
            reasoning_tokens?: number;
            /** Format: int64 */
            total_tokens?: number;
            /**
             * @description Whether the ledger holds any row for this scope in this period.
             *     FALSE means no data, which is NOT the same claim as no calls — the
             *     accumulated `spend` may still be non-zero for a period that began
             *     before the ledger did.
             */
            usage_events_available: boolean;
        };
        UsageModelEntry: {
            /**
             * Format: int64
             * @description Billed requests, model calls and metered tool operations together.
             */
            api_requests: number;
            /** Format: int64 */
            completion_tokens: number;
            /** @description The model, or for a tool row the operation (`web_search`). */
            model: string;
            /**
             * @description `tool` for a metered tool operation, which bills per unit and has
             *     no tokens; `llm` for a model call.
             * @enum {string}
             */
            operation?: "llm" | "tool";
            /** Format: int64 */
            prompt_tokens: number;
            /** @description The model provider, or for a tool row the vendor (`tavily`). */
            provider: string;
            /**
             * Format: int64
             * @description The part of completion_tokens the providers reported as reasoning (ADR-0038 decision 5). A subset, not an addition. 0 for a request whose provider reports none, and for a request billed before shared migration 0225.
             * @example 600
             */
            reasoning_tokens?: number;
            /** @description USD for the model. REMOVED for a caller who may not see amounts. */
            spend?: number | null;
            /** Format: int64 */
            total_tokens: number;
            /**
             * @description What `units` counts (`second` is cloud browser engine time). Absent on an llm row.
             * @enum {string}
             */
            unit?: "request" | "credit" | "page" | "second";
            /**
             * Format: int64
             * @description Units a tool row consumed. Absent on an llm row.
             */
            units?: number;
        };
        UsageReport: {
            /**
             * @description Present for scope=project only.
             * @enum {string}
             */
            budget_period?: "monthly";
            /** @description Present for scope=user only. See MemberBudget.enforced. */
            enforced?: boolean;
            /** Format: uuid */
            project_id: string;
            /** @enum {string} */
            scope: "project" | "user";
            /**
             * Format: uuid
             * @description Null for scope=project.
             */
            user_id: string | null;
        } & components["schemas"]["UsageDimensions"] & components["schemas"]["BudgetState"];
        VersionMeta: {
            /** @description Written by UpdateAttachmentStorage as {"toolkit_id": "..."} (eliteacore/handler.go:1777-1781). */
            attachment_storage?: {
                /** Format: uuid */
                toolkit_id?: string;
            };
            /** @description What the agent may do beyond its tools. Absent is none. A save whose block is not an object of booleans is refused with 422 capabilities_block_invalid. */
            capabilities?: ({
                /** @description The agent may propose, with the propose_agent tool, that a temporary sub-agent it started become a saved agent (ADR-0050 decision 5a). The person it works for must also hold models.applications.applications.create. */
                can_propose_agents?: boolean;
                /** @description The agent is a workforce manager (ADR-0050 decision 5l): it may propose, with the propose_dismissal tool, a ladder stage for another agent of the project. It never decides; a person holding agents.workforce.manage does. Guards refuse a proposal against itself, its hirer, a higher tier, another workforce manager, a critical-tier agent or one under legal hold. */
                can_review_agents?: boolean;
            } & {
                [key: string]: boolean;
            }) | null;
            category?: string;
            /**
             * @description Whether the agent must cite its sources (ADR-0043 decision 5). With `required`, the worker numbers the tool results the model sees, asks the model to cite them as [n], and stores a grounding indicator on the answer (`meta.grounding` of the message). Null, absent or `off` is no citation rule. A save with another value is refused with 400. Pipelines and nested agents ignore it.
             * @enum {string|null}
             */
            citations?: "off" | "required" | null;
            /** @description What the agent sees of a conversation (ADR-0050 decision 9). The history it gets on each turn is its own view: visible messages only, each peer labelled, never another agent's tool calls, results or thinking, sized by its own model's window. Absent is history full, include_side_talk party. A save with an invalid block is refused with 422 context_block_invalid. */
            context?: components["schemas"]["AgentContextSettings"] | null;
            icon_meta?: {
                [key: string]: unknown;
            };
            /** @description Identifiers of the agent's enabled internal tools (e.g. "internal_mcp"). `lazy_tools_mode` is deprecated (ADR-0073): the platform sends a short index of the tools by itself, so the entry is accepted, kept and ignored. Client-owned: elitea-main never inspects the key — UpdateVersion assigns the whole meta map it receives (applications/handler.go:826-828) — but the legacy UI writes it here and the replatformed edit page both reads and writes it, so it is modelled rather than left to the passthrough marker below. */
            internal_tools?: string[];
            /** @description "Keep ready" of the built-in modules (ADR-0073): the names, as in `internal_tools`, of the modules whose tool definitions are always sent to the model with the agent's requests, as long as they fit. A version without the key keeps none ready. Any other shape answers 400. */
            keep_ready_modules?: string[];
            /** @description The agent's own memory (ADR-0050 decision 1b). Absent is memory off, which is every agent saved before memory existed; a new agent's first version gets enabled true, write auto_attended. A save with an invalid block is refused with 422 memory_block_invalid. */
            memory?: components["schemas"]["AgentMemorySettings"] | null;
            /** @description NOTE(#898): the editor's free-text "Editor Notes". It has no column of its own on `application_versions` and is not meant to: the legacy runtime stores it inside this same jsonb (elitea_issues issue 5410 chose the blob over a per-tenant schema migration), folding the top-level `notes` write field in (legacy/plugins/elitea_core/utils/application_utils.py:191-211) and lifting it back out on read (models/pd/version.py:297-307). This service does the same, and additionally leaves the key in place here — the agent editor round-trips `meta` wholesale, so deleting it from the read would make an ordinary save of any other field erase the notes. Documentation only: never sent to the model, to chat, or to execution. */
            notes?: string;
            /** @description The shape the agent's final answer must have (ADR-0043 decision 2). Null or absent is no contract. A save with an invalid contract is refused with 422 OUTPUT_CONTRACT_INVALID. */
            output_contract?: components["schemas"]["OutputContract"] | null;
            /** Format: uuid */
            parent_author_id?: string;
            /** Format: uuid */
            parent_entity_id?: string;
            /** Format: uuid */
            parent_project_id?: string;
            /** @description The agent's heartbeat (ADR-0050 decision 2): how often it wakes, its quiet hours, what it reads, where it acts and its daily limits. The heartbeat reads the block of the published release. A save with an invalid block is refused with 422 proactivity_invalid. */
            proactivity?: components["schemas"]["AgentProactivity"] | null;
            /** @description The author's run caps of this agent (ADR-0041 decision 3). Each key LOWERS the platform's cap for the agent's risk tier (Configuration › Run caps); the lower value applies. A save that sets a value above the tier's cap is refused with 422 RUN_CAP_ABOVE_TIER. Omit a key, or set it to null, to keep the tier's cap. `step_limit` still bounds each agent loop: with `max_model_turns` the lower of the two stops first. */
            run_caps?: components["schemas"]["VersionRunCaps"] | null;
            /** Format: uuid */
            source_version_id?: string;
            step_limit?: number | null;
            /** @description The agent's tool envelope (ADR-0050 decision 3): per-tool call limits, the tools it may use unattended, and the tools its sub-agents may get. Main freezes it, with the platform's agents ceilings, into each run; nested agents follow the root agent's. A save with an invalid block is refused with 422 tool_envelope_invalid. */
            tool_envelope?: components["schemas"]["AgentToolEnvelope"] | null;
            /** @description Client contract 1.121 (ADR-0050 amendment 3, decision 3). "Use project skills": with it on, an agent chat turn of this version may get the skill catalogue, the project skills the person the turn runs for can read, which the model lists with list_skills and loads with load_skill. The conversation's "Let the model use project skills" must be on too. A new agent's first draft has it on; a version without the key has it off, and a new version made from one stays off. Part of the version, so a change request shows it. A change is audited. Only true or false; any other value answers 400. The MCP builder's version write keeps the stored value. */
            use_project_skills?: boolean;
            /** @description Written into meta on create when the request carries variables (applications/handler.go:430, 747-752). */
            variables?: components["schemas"]["VersionVariable"][];
        } & {
            [key: string]: unknown;
        };
        /** @description The author's per-agent run caps. Every value is positive; a count is a whole number and max_spend (US dollars) has at most four decimals. */
        VersionRunCaps: {
            max_model_turns?: number | null;
            /** Format: int64 */
            max_records_read?: number | null;
            max_spend?: number | null;
            max_tool_calls?: number | null;
        };
        /** @description NOTE(W2): tag entries emitted by ExportImportGet (eliteacore/handler.go:2650-2655 — name always a scanned string there) and Fork's response echo (:2431-2438), which builds entries from unvalidated client maps: a fork payload tag without a name yields {"name": null, ...}. Hence name is nullable and not required. NOTE(#345): the same shape is now also the WRITE shape — `tags` on VersionWriteRequest refs this schema, matching the legacy runtime's own PromptTagUpdateModel (name, optional data, optional id). */
        VersionTag: {
            data?: unknown;
            /**
             * Format: uuid
             * @description NOTE(#345): the `tags` row this association points at. The applications handler emits it on every version-detail read (versionTags, internal/api/v2/applications/handler.go). The export and fork echoes project name and data only, so it is optional. A write ignores it: the handler matches a tag by name, the same way the legacy runtime does (legacy/plugins/elitea_core/utils/application_utils.py:219-226).
             */
            id?: string;
            name?: string | null;
        };
        /** @description NOTE(W2): two row shapes merged into one `tools` array — entity_tool_mapping rows carry id/tool_id/entity_type/selected_tools, plus the joined elitea_tools payload under `config` in fetchVersionDetails (applications/handler.go:256-271) but under `settings` in GetVersionExpanded (:1101-1114) and publicApplicationDetail (eliteacore/handler.go:1411-1425); application_tools rows carry id/name/type/settings plus author_id in fetchVersionDetails and author_id in GetVersionExpanded, and publicApplicationDetail emits the sub-agent references as their own entries. `project_id` names the project the tool belongs to and is emitted by GetVersionExpanded on EVERY tool and by publicApplicationDetail on the sub-agent entries; it is what lets the runtime say which tenant schema an `application`-type tool refers to. Only `id` is common to all. The IMPORT and the FORK echoes carry a third shape: the import names each link it wrote with `id`, `name` and `type` taken from the toolkit it imported (eliteacore/handler.go, the link phase of ExportImportPost) — the two literals `"custom"` and `""` that stood there named no toolkit at all — and the fork writes an empty list, because it copies no toolkit. `id` names the toolkit on every path. */
        VersionToolRef: {
            /** Format: uuid */
            author_id?: string;
            config?: components["schemas"]["ToolSettings"];
            entity_type?: string;
            /**
             * Format: uuid
             * @description The toolkit that the version uses (the same id as tool_id), or the agent, for a sub-agent row of an old tenant.
             */
            id: string;
            /** @description "Keep ready" of this link (ADR-0073). True: the definitions of this toolkit's tools are always sent to the model with the agent's requests, as long as they fit (at most 20% of the model's input, toolkits in the order of the agent page). Absent reads as false. It is part of the version: publish, fork, export, import, agent files and the Marketplace carry it. A request that does not state it never changes the stored value. */
            keep_ready?: boolean;
            name?: string;
            /** Format: uuid */
            project_id?: string;
            selected_tools?: components["schemas"]["SelectedTools"];
            settings?: components["schemas"]["ToolSettings"];
            /** Format: uuid */
            tool_id?: string;
            type?: string;
        };
        /** @description NOTE(W2): DB-backed paths always emit both keys as strings (applications/handler.go:318-321; eliteacore ExportImportGet :2629). The echo paths do NOT guarantee that: CreateVersion returns the client's raw variables array verbatim (applications/handler.go: 772-778, 797 — keys may be absent entirely) and Fork rebuilds entries from unvalidated client maps (eliteacore/handler.go:2421-2428 — "name"/"value" marshal as null when missing). Hence no required list and nullable on both. */
        VersionVariable: {
            name?: string | null;
            value?: string | null;
        };
        VersionWriteRequest: {
            /** @description Defaults to "openai" when empty on the CREATE paths (handler.go:398-400, 731-733). On the PUT, omit the key to leave the stored value alone; an explicit empty string is REFUSED with a 400, for the same reason as `name` (issue 824). */
            agent_type?: string;
            /** @description ADR-0050 decision 6. Omit the key to leave the stored pack alone; null clears it; an object replaces it whole and also writes its still into `meta.icon_meta`, so a client that reads only the old field shows it. Every url must be media uploaded to this project (`/api/v2/agent_media/{this project}/...`). A pack that breaks a rule is REFUSED with a 400 `avatar_pack_invalid` before anything is written. */
            avatar_pack?: components["schemas"]["AgentAvatarPackV1"] | null;
            conversation_starters?: components["schemas"]["ConversationStarters"];
            /** @description PUT only. The hex SHA-256 of the instructions the caller read. When it is sent, the save is refused with a 409 whose `error` is `version_instructions_changed` unless the stored instructions still have that digest; the check runs under the version's row lock, in the same transaction as the write, so a newer edit is never overwritten. Omit it for no precondition. */
            expected_instructions_sha256?: string;
            /** @description Omit the key to leave the stored text alone. An explicit empty string CLEARS the column — it is the clearing value, since the property is not nullable and a client must be able to erase the text it wrote (issue 824). */
            instructions?: string;
            llm_settings?: components["schemas"]["LlmSettings"];
            /** @description A PATCH on the PUT, not the whole object. `meta` is a bag of keys owned by different features — `step_limit` (the number the runtime admits an agent on), `icon_meta`, `internal_tools`, `variables`, and the three fork-provenance keys — and no client sends them all. Send the keys you are changing; the server merges them into the stored object and leaves every key you omit alone. A key you DO send replaces its own value outright, so an empty array clears the array it names. Omit the property entirely to leave the whole object untouched. On the two create paths there is nothing to merge into: the object is stored as sent, with a default `step_limit` added when it carries none and the top-level `variables` folded in. */
            meta?: components["schemas"]["VersionMeta"];
            /** @description Omit the key to leave the stored name alone. An explicit empty string is REFUSED with a 400 on the PUT: the column is NOT NULL and unique per application, and the create paths substitute the default version name for an empty value, so a blank name is not a state the platform can read back (issue 824). */
            name?: string;
            /** @description NOTE(#898): the editor's free-text notes, accepted at the top level the way the legacy runtime accepts them and folded into `meta.notes` by every write path (create, create-version and the PUT). Omit the key to leave the stored value alone; an explicit empty string clears it. Longer than 1000 characters is REFUSED with a 400 — the legacy runtime's own ceiling (models/pd/version.py:116). The agent editor sends the value inside `meta` instead, which is the same store; both spellings are accepted so a client written against the legacy runtime keeps working. */
            notes?: string;
            /** @description Pipeline flow-graph layout ({nodes, edges, orientation, layout_version}). Written verbatim to the application_versions.pipeline_settings jsonb column by create and update operations. On update, omit the key to leave the stored value untouched. */
            pipeline_settings?: components["schemas"]["PipelineSettings"];
            /** @description ADR-0050 decision 1a. Omit the key to leave the stored soul alone; null clears it; an object replaces it whole. An object that fails AgentSoulV1 is REFUSED with a 400 before anything is written: `soul_capability_key` names a key that would read as a grant (tools, credentials, permissions and the like), `soul_too_large` a document over 16384 bytes of text, `soul_invalid` anything else. */
            soul?: components["schemas"]["AgentSoulV1"] | null;
            /** @description NOTE(#345): the version's topical tags. Send the key to replace the stored set; an empty array removes every association row. Omit the key to leave the stored set alone. Each entry is matched by `name`: an existing `tags` row is reused, a new name creates one. The application and version create paths persist supplied tags and return the stored set. PUT persists the supplied set and leaves existing tags unchanged when the key is absent. */
            tags?: components["schemas"]["VersionTag"][];
            variables?: components["schemas"]["VersionVariable"][];
            /** @description Omit the key to leave the stored text alone. An explicit empty string CLEARS the column, exactly as for `instructions` (issue 824). */
            welcome_message?: string;
        } & {
            [key: string]: unknown;
        };
        /** @description Contract 1.29. A reference to a GitHub or GitLab configuration, the way a toolkit setting holds one, with its type: a configuration of the project (or a shared one), or with `private` one of the caller's own. Never a secret. NOTE(W2): internal/application/workspacehandoff/forge_credential.go:25. */
        WorkspaceForgeCredential: {
            elitea_title: string;
            private: boolean;
            /**
             * @description The configuration's type, which is the forge the cloud pushes to.
             * @enum {string}
             */
            type: "github" | "gitlab";
        };
        /** @description Contract 1.33 (ADR-0045 decision 8). A finished cloud run of the current handoff: an unattended chain that ended, or a cloud turn that is not a chain link. NOTE(W2): internal/api/v2/workspacehandoff/route.go (`cloudRunView`). */
        WorkspaceHandoffCloudRun: {
            /** @description The chain's last run, or the turn. */
            execution_id: string;
            /** Format: date-time */
            finished_at: string;
            /** @description `completed`, `failed`, `waiting` (a pause waits for a person), `limit_reached` or `cancelled`. A desktop with `take_back_when_done` takes the thread back on `completed`. */
            outcome: string;
        };
        /** @description An empty object. */
        WorkspaceHandoffEmpty: Record<string, never>;
        /** @description NOTE(W2): internal/api/v2/workspacehandoff/route.go:336 (`erase`). */
        WorkspaceHandoffErased: {
            /** Format: int64 */
            epoch: number;
            state: string;
        };
        /** @description A refused handoff or store call. `error` is a machine code (the operations name theirs); `details` is set for `ref_conflict`, `env_name_denied`, `path_denied` and `cloud_handoff_disabled`. NOTE(W2): internal/api/v2/workspacehandoff/route.go:740 (`writeError`). */
        WorkspaceHandoffError: {
            details?: components["schemas"]["WorkspaceHandoffErrorDetails"];
            error: string;
            /** @description Contract 1.33. With `unattended_grant_refused`, the refused grant field; with `continue_refused`, the refused `continue` field (`mode`). */
            field?: string;
            /** @description Contract 1.33. With `chain_limit_reached`, the limit the chain reached: `continuations`, `spend` or `deadline`. */
            limit?: string;
            message?: string;
            /** @description Contract 1.33. With `unattended_grant_refused` (a complete with `continue`): why the grant was refused, as on a local turn. With `continue_refused`: why the cloud cannot run the continue (`mode`: a cloud turn has no plan mode). */
            reason?: string;
            /** @description Contract 1.33. With `unattended_grant_refused`, the refused `toolkit_name/tool_name`. */
            tool?: string;
        };
        /** @description `current` for `ref_conflict` (the stored value, null when absent, of every ref the publish named), `names` for `env_name_denied`, `paths` for `path_denied`, `reason` for `cloud_handoff_disabled`. */
        WorkspaceHandoffErrorDetails: {
            current?: components["schemas"]["WorkspaceNullableRefMap"];
            names?: string[];
            paths?: string[];
            /** @description `cloud_handoff_disabled`: one of `platform_off`, `project_off`, `device_off`, `no_executor`, `storage_encryption_unconfirmed`. */
            reason?: string;
        };
        /** @description Contract 1.29. NOTE(W2): internal/api/v2/workspacehandoff/route.go:832 (`setPullRequestCredential`). */
        WorkspaceHandoffPullRequestCredential: {
            pull_request_credential: components["schemas"]["WorkspaceForgeCredential"] | null;
        };
        WorkspaceHandoffPullRequestCredentialUpdate: {
            /** @description The configuration to push and open pull requests through; null clears the choice. */
            credential: components["schemas"]["WorkspaceForgeCredential"] | null;
        };
        /**
         * @description The banner state; only `state` and `epoch` when the thread has no handoff. NOTE(W2): internal/api/v2/workspacehandoff/route.go:288 (`state`).
         * @example {
         *       "state": "CLOUD_IDLE",
         *       "epoch": 4,
         *       "reclaim_pending": false,
         *       "rest_pending": false,
         *       "handoff_id": "6f1c2a8e-3b4d-4e5f-8a9b-0c1d2e3f4a5b",
         *       "device_name": "Work laptop",
         *       "history_mode": "none",
         *       "has_upstream": true,
         *       "stats": {
         *         "files": 412,
         *         "bytes": 1830400,
         *         "excluded_count": 0
         *       },
         *       "cloud_sha": "8d2f1c0b9a8e7d6c5b4a39281706f5e4d3c2b1a0",
         *       "updated_at": "2026-11-04T10:15:02.120Z",
         *       "delete_after": "2026-11-11T10:15:02.120Z",
         *       "workspace_bytes": 2097152,
         *       "pull_request_credential": null,
         *       "take_back_when_done": true,
         *       "last_cloud_run": {
         *         "outcome": "completed",
         *         "execution_id": "3e9a1b7c5d2f4e6a8b0c1d2e3f4a5b6c",
         *         "finished_at": "2026-11-04T10:15:02Z"
         *       }
         *     }
         */
        WorkspaceHandoffState: {
            cloud_sha?: string | null;
            /** Format: date-time */
            delete_after?: string | null;
            device_name?: string;
            /** Format: int64 */
            epoch: number;
            /** Format: uuid */
            handoff_id?: string;
            has_upstream?: boolean;
            history_mode?: string;
            /** @description Contract 1.33. The last finished cloud chain or cloud turn of the current handoff; null while none finished, outside CLOUD_IDLE and CLOUD_RUNNING, and whenever `take_back_when_done` is false (only the take back reads it, so the polled banner does not pay for it). */
            last_cloud_run?: components["schemas"]["WorkspaceHandoffCloudRun"] | null;
            /** @description Contract 1.29. The GitHub or GitLab configuration the owner chose for the cloud executor's pushes and pull requests; null when none. */
            pull_request_credential?: components["schemas"]["WorkspaceForgeCredential"] | null;
            reclaim_pending?: boolean;
            /** @description Contract 1.25. True while the owner's desktop may take back the cloud turns the last release left (LOCAL, within the return grace `delete_after`), and during that take back (RECLAIMING). */
            rest_pending?: boolean;
            /** @description LOCAL, HANDING_OFF, CLOUD_IDLE, CLOUD_RUNNING or RECLAIMING. */
            state: string;
            stats?: components["schemas"]["WorkspaceHandoffStats"];
            /** @description Contract 1.33 (ADR-0045 decision 8). The owner asked, at send, that the desktop take the thread back by itself when its cloud run completes. Main never takes a thread back by itself: the owner's desktop reads this flag and `last_cloud_run` and takes the thread back. Cleared by a take back, a release, an expiry or an erase. */
            take_back_when_done?: boolean;
            /** Format: date-time */
            updated_at?: string;
            /** Format: int64 */
            workspace_bytes?: number;
        };
        /** @description What the desktop declares at send. `excluded` lists `./path` strings left on the laptop. NOTE(W2): internal/application/workspacehandoff/types.go:119 (`Stats`). */
        WorkspaceHandoffStats: {
            /** Format: int64 */
            bytes?: number;
            /** @description Paths on the owner's computer. The state route returns them to the thread's owner only. */
            excluded?: string[];
            /**
             * Format: int64
             * @description The number of excluded paths. Set by the state route for every reader; ignored on send.
             */
            excluded_count?: number;
            /** Format: int64 */
            files?: number;
            /** Format: int64 */
            scan_findings?: number;
            /** Format: int64 */
            unpacked_bytes?: number;
        };
        /** @description Ref name to commit sha, null when the ref does not exist. */
        WorkspaceNullableRefMap: {
            [key: string]: string | null;
        };
    };
    responses: {
        /** @description Bad request */
        400: {
            headers: {
                [name: string]: unknown;
            };
            content: {
                "application/json": components["schemas"]["ErrorResponse"];
            };
        };
        /** @description Unauthorized */
        401: {
            headers: {
                [name: string]: unknown;
            };
            content: {
                "application/json": components["schemas"]["ErrorResponse"];
            };
        };
        /** @description Forbidden */
        403: {
            headers: {
                [name: string]: unknown;
            };
            content: {
                "application/json": components["schemas"]["ErrorResponse"];
            };
        };
        /** @description Not found */
        404: {
            headers: {
                [name: string]: unknown;
            };
            content: {
                "application/json": components["schemas"]["ErrorResponse"];
            };
        };
        /** @description Conflict */
        409: {
            headers: {
                [name: string]: unknown;
            };
            content: {
                "application/json": components["schemas"]["ErrorResponse"];
            };
        };
        /** @description Internal server error */
        500: {
            headers: {
                [name: string]: unknown;
            };
            content: {
                "application/json": components["schemas"]["ErrorResponse"];
            };
        };
        /** @description 426 Upgrade Required: the native client's `X-Client-Version` is below the minimum this deployment serves it; `X-Min-Client-Version` repeats the minimum. Deliberately WITHOUT the `Upgrade` header RFC 9110 requires on a 426: the upgrade is of the app, not of a protocol. */
        ClientUpgradeRequired: {
            headers: {
                "X-Min-Client-Version"?: string;
                [name: string]: unknown;
            };
            content: {
                "application/json": components["schemas"]["ClientUpgradeRequiredError"];
            };
        };
        /** @description 400: a native client's `X-Client-Version` does not parse as MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Only callers authenticated by a native access token are judged. */
        InvalidClientVersion: {
            headers: {
                [name: string]: unknown;
            };
            content: {
                "application/json": components["schemas"]["InvalidClientVersionError"];
            };
        };
        /** @description 410 Gone: the `changes_since` cursor is older than the tombstone retention; the client discards its cache for this list and resyncs with `changes_since=0`. */
        SyncCursorExpired: {
            headers: {
                [name: string]: unknown;
            };
            content: {
                "application/json": components["schemas"]["SyncCursorError"];
            };
        };
    };
    parameters: {
        /** @description Maximum number of items to return */
        Limit: number;
        /** @description Number of items to skip before starting to collect results */
        Offset: number;
        /** @description Project identifier (extracted from URL path) */
        ProjectId: string;
        /** @description The run (execution) id. */
        RunStepRunId: string;
        /** @description The signal's event id (the `event_id` of its `elitea.audit.v1` envelope). Never a blocked-notice reference. An id the caller's partition does not hold answers 404. */
        SecuritySignalId: string;
        /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
        XClientVersion: string;
    };
    requestBodies: never;
    headers: never;
    pathItems: never;
}
export type $defs = Record<string, never>;
export interface operations {
    getClientDiscovery: {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description The discovery document. */
            200: {
                headers: {
                    "Cache-Control"?: string;
                    ETag?: string;
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["DiscoveryDocument"];
                };
            };
            /** @description If-None-Match matched the current entity tag. */
            304: {
                headers: {
                    ETag?: string;
                    [name: string]: unknown;
                };
                content?: never;
            };
            /** @description A source of the document is unavailable; retry. */
            503: {
                headers: {
                    "Retry-After"?: string;
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ErrorResponse"];
                };
            };
        };
    };
    getAgentMedia: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description <sha256 hex>.<ext>, ext one of png, jpg, webp, svg, mp4, webm */
                file: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description The file bytes */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "image/jpeg": string;
                    "image/png": string;
                    "image/svg+xml": string;
                    "image/webp": string;
                    "video/mp4": string;
                    "video/webm": string;
                };
            };
            /** @description The requested byte range */
            206: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "video/mp4": string;
                    "video/webm": string;
                };
            };
            404: components["responses"]["404"];
        };
    };
    listObjects: {
        parameters: {
            query?: {
                cursor?: string;
                delimiter?: string;
                limit?: number;
                prefix?: string;
            };
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                bucket: string;
                projectID: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Object listing */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    /**
                     * @example {
                     *       "common_prefixes": [
                     *         "acme--notes-service--main/"
                     *       ],
                     *       "objects": [
                     *         {
                     *           "key": "acme--notes-service--main/wiki_manifest_20260101T000000Z-0000000a.json",
                     *           "size_bytes": 2048,
                     *           "media_type": "application/json",
                     *           "etag": "5f3a1c7e9b2d4a6c8e0f2a4b6c8d0e2f",
                     *           "modified_at": "2026-01-01T00:00:00Z"
                     *         },
                     *         {
                     *           "key": "acme--notes-service--main/wiki_pages/overview/getting-started.md",
                     *           "size_bytes": 1536,
                     *           "media_type": "text/markdown; charset=utf-8",
                     *           "etag": "00b2c3d4e5f60718293a4b5c6d7e8f9",
                     *           "modified_at": "2026-01-01T00:00:00Z"
                     *         },
                     *         {
                     *           "key": "acme--notes-service--main/wiki_pages/overview/architecture-data-flow.md",
                     *           "size_bytes": 2240,
                     *           "media_type": "text/markdown; charset=utf-8",
                     *           "etag": "01b2c3d4e5f60718293a4b5c6d7e8f9",
                     *           "modified_at": "2026-01-01T00:00:00Z"
                     *         },
                     *         {
                     *           "key": "acme--notes-service--main/wiki_pages/components/note-storage.md",
                     *           "size_bytes": 2240,
                     *           "media_type": "text/markdown; charset=utf-8",
                     *           "etag": "02b2c3d4e5f60718293a4b5c6d7e8f9",
                     *           "modified_at": "2026-01-01T00:00:00Z"
                     *         },
                     *         {
                     *           "key": "acme--notes-service--main/wiki_pages/components/search-ranking.md",
                     *           "size_bytes": 1792,
                     *           "media_type": "text/markdown; charset=utf-8",
                     *           "etag": "03b2c3d4e5f60718293a4b5c6d7e8f9",
                     *           "modified_at": "2026-01-01T00:00:00Z"
                     *         },
                     *         {
                     *           "key": "acme--notes-service--main/wiki_pages/components/bearer-tokens.md",
                     *           "size_bytes": 1408,
                     *           "media_type": "text/markdown; charset=utf-8",
                     *           "etag": "04b2c3d4e5f60718293a4b5c6d7e8f9",
                     *           "modified_at": "2026-01-01T00:00:00Z"
                     *         }
                     *       ]
                     *     }
                     */
                    "application/json": components["schemas"]["ListObjectsResponse"];
                };
            };
            400: components["responses"]["InvalidClientVersion"];
            401: components["responses"]["401"];
            403: components["responses"]["403"];
            /** @description Not found */
            404: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["Error"];
                };
            };
            426: components["responses"]["ClientUpgradeRequired"];
        };
    };
    downloadObject: {
        parameters: {
            query?: never;
            header?: {
                Range?: string;
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                bucket: string;
                /** @description May itself contain `/` characters. */
                key: string;
                projectID: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Full object */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/octet-stream": string;
                };
            };
            /** @description Partial content (Range honoured) */
            206: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/octet-stream": string;
                };
            };
            400: components["responses"]["InvalidClientVersion"];
            401: components["responses"]["401"];
            403: components["responses"]["403"];
            /** @description Not found */
            404: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["Error"];
                };
            };
            426: components["responses"]["ClientUpgradeRequired"];
        };
    };
    listNativeDevices: {
        parameters: {
            query?: {
                include_revoked?: boolean;
            };
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description The caller's devices. */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["NativeDeviceList"];
                };
            };
            400: components["responses"]["InvalidClientVersion"];
            401: components["responses"]["401"];
            /** @description No native client is registered on this deployment. */
            404: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["NativeOAuthError"];
                };
            };
            426: components["responses"]["ClientUpgradeRequired"];
        };
    };
    revokeNativeDevice: {
        parameters: {
            query?: never;
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                device_id: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Revoked. */
            204: {
                headers: {
                    [name: string]: unknown;
                };
                content?: never;
            };
            400: components["responses"]["InvalidClientVersion"];
            401: components["responses"]["401"];
            /** @description Not one of the caller's devices. */
            404: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["NativeOAuthError"];
                };
            };
            426: components["responses"]["ClientUpgradeRequired"];
        };
    };
    revokeNativeToken: {
        parameters: {
            query?: never;
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/x-www-form-urlencoded": components["schemas"]["NativeRevokeRequest"];
            };
        };
        responses: {
            /** @description Revoked, or nothing to revoke. No body. */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content?: never;
            };
            /** @description invalid_request. */
            400: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["NativeOAuthError"];
                };
            };
            /** @description invalid_client (the client is not registered). */
            401: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["NativeOAuthError"];
                };
            };
            /** @description No native client is registered on this deployment. */
            404: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["NativeOAuthError"];
                };
            };
            /** @description Too many requests from this address; see Retry-After. */
            429: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["NativeOAuthError"];
                };
            };
            /** @description temporarily_unavailable. */
            503: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["NativeOAuthError"];
                };
            };
        };
    };
    exchangeNativeToken: {
        parameters: {
            query?: never;
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path?: never;
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/x-www-form-urlencoded": components["schemas"]["NativeTokenRequest"];
            };
        };
        responses: {
            /** @description A new token pair. Cache-Control is no-store. */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["NativeTokenResponse"];
                };
            };
            /** @description invalid_request (including an X-Client-Version that does not parse), unsupported_grant_type, invalid_grant or invalid_target. */
            400: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["NativeOAuthError"];
                };
            };
            /** @description invalid_client (the client is unknown or disabled), or device_revoked: the refresh token's device session was revoked, expired, deactivated or reused, and the client must wipe its local data. */
            401: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["NativeOAuthError"] | components["schemas"]["DeviceRevokedError"];
                };
            };
            /** @description access_denied: an `mcp` client may not act for this person now (an active elevation, or the reserved break-glass account). */
            403: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["NativeOAuthError"];
                };
            };
            /** @description No native client is registered on this deployment. */
            404: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["NativeOAuthError"];
                };
            };
            426: components["responses"]["ClientUpgradeRequired"];
            /** @description Too many failed requests; see Retry-After. */
            429: {
                headers: {
                    "Retry-After"?: string;
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["NativeOAuthError"];
                };
            };
            /** @description temporarily_unavailable; retry after Retry-After. */
            503: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["NativeOAuthError"];
                };
            };
        };
    };
    permissionList: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Permission array */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["Permission"][];
                };
            };
            401: components["responses"]["401"];
            403: components["responses"]["403"];
        };
    };
    getBrandingPackJSON: {
        parameters: {
            query?: {
                /** @description Content version token — the current ETag value without quotes, as `brand_pack_url` in the discovery document carries it. */
                v?: string;
            };
            header?: never;
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description The resolved brand pack. */
            200: {
                headers: {
                    "Cache-Control"?: string;
                    /** @description Strong entity tag of this response body. */
                    ETag?: string;
                    /** @description Comma-separated contributing layers (`default`, `file`, `db`). */
                    "X-Elitea-Brand-Layers"?: string;
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["BrandPack"];
                };
            };
            /** @description The `?v=` token does not match the current ETag value; Location points at the current-version URL. */
            302: {
                headers: {
                    Location?: string;
                    [name: string]: unknown;
                };
                content?: never;
            };
            /** @description If-None-Match matched the current entity tag. */
            304: {
                headers: {
                    ETag?: string;
                    [name: string]: unknown;
                };
                content?: never;
            };
        };
    };
    listConfigurations: {
        parameters: {
            query?: {
                /** @description Adds the `shared` block, read from the PUBLIC project's schema and never from the caller's own. Without a configured public project the block stays empty. That is the honest answer: the caller's own schema is a wrong answer, not a fallback. */
                include_shared?: boolean;
                /** @description Page size. The default is 20 and the clamp is 200. */
                limit?: number;
                offset?: number;
                /** @description Label search. A value longer than 1024 characters is refused with 400. It is not truncated. */
                query?: string;
                /** @description Repeatable. The client fires ONE request per section, and this filter used to be ignored: every section received the whole table, so one credential rendered under all seven headings. */
                section?: string[];
                shared_limit?: number;
                shared_offset?: number;
                sort_by?: string;
                sort_order?: "asc" | "desc";
                /** @description Repeatable credential-type filter, for example `sharepoint`. */
                type?: string[];
            };
            header?: never;
            path: {
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description One page of configurations */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ConfigurationListResponse"];
                };
            };
            /** @description A filter is out of bounds: more than 64 values, a value longer than 128 characters, or a `query` longer than 1024 characters. */
            400: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ErrorResponse"];
                };
            };
            401: components["responses"]["401"];
            403: components["responses"]["403"];
            500: components["responses"]["500"];
            /** @description The configuration store is not available. */
            503: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ErrorResponse"];
                };
            };
        };
    };
    listConfigurationModels: {
        parameters: {
            query?: {
                include_shared?: boolean;
                section?: string;
            };
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description The model catalogue for this project */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ConfigurationModelListResponse"];
                };
            };
            400: components["responses"]["400"];
            401: components["responses"]["401"];
            403: components["responses"]["403"];
            426: components["responses"]["ClientUpgradeRequired"];
            500: components["responses"]["500"];
        };
    };
    setAgentMemoryOptOut: {
        parameters: {
            query?: never;
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                application_id: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": {
                    opted_out: boolean;
                };
            };
        };
        responses: {
            /** @description The stored choice */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": {
                        opted_out: boolean;
                    };
                };
            };
            400: components["responses"]["400"];
            401: components["responses"]["401"];
            403: components["responses"]["403"];
            426: components["responses"]["ClientUpgradeRequired"];
        };
    };
    listAgentMemory: {
        parameters: {
            query?: {
                /** @description Only entries created at or after this time. */
                created_after?: string;
                /** @description Only entries created before this time. */
                created_before?: string;
                kind?: components["schemas"]["AgentMemoryKind"];
                limit?: number;
                offset?: number;
                query?: string;
                /** @description Who wrote the entry's current version: agent or person (another value is 400). */
                source?: string;
                status?: components["schemas"]["AgentMemoryStatus"];
                subject_user_id?: string;
            };
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                application_id: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description The entries the caller may see */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["AgentMemoryList"];
                };
            };
            400: components["responses"]["400"];
            401: components["responses"]["401"];
            403: components["responses"]["403"];
            426: components["responses"]["ClientUpgradeRequired"];
        };
    };
    deleteAgentMemoryEntry: {
        parameters: {
            query?: never;
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                application_id: string;
                entry_id: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Deleted */
            204: {
                headers: {
                    [name: string]: unknown;
                };
                content?: never;
            };
            400: components["responses"]["InvalidClientVersion"];
            401: components["responses"]["401"];
            /** @description (code memory_change_forbidden) The caller may not delete this entry */
            403: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["AgentMemoryRefusal"];
                };
            };
            /** @description (code not_found) No such entry, or not visible to the caller */
            404: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["AgentMemoryRefusal"];
                };
            };
            426: components["responses"]["ClientUpgradeRequired"];
        };
    };
    getAgentWorkforce: {
        parameters: {
            query?: never;
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                application_id: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description The agent's workforce state */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["AgentWorkforceAgent"];
                };
            };
            400: components["responses"]["400"];
            401: components["responses"]["401"];
            403: components["responses"]["403"];
            /** @description (code not_found) No such agent or proposal in this project */
            404: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["AgentWorkforceRefusal"];
                };
            };
            426: components["responses"]["ClientUpgradeRequired"];
        };
    };
    listAgentWorkforceProposals: {
        parameters: {
            query?: {
                application_id?: string;
                /** @description Omitted: the ladder's proposals (dismiss and demote). hire_listing or feedback_report: that kind. marketplace: both. dismiss, demote or all. The Marketplace kinds are the agent manager's to read. */
                kind?: string;
                limit?: number;
                offset?: number;
                /** @description proposed, asked_owner, approved, rejected or all */
                status?: string;
            };
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description The proposals */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": {
                        rows: components["schemas"]["AgentWorkforceProposal"][];
                        total: number;
                    };
                };
            };
            400: components["responses"]["400"];
            401: components["responses"]["401"];
            403: components["responses"]["403"];
            426: components["responses"]["ClientUpgradeRequired"];
        };
    };
    listApplicationSkills: {
        parameters: {
            query?: never;
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                app_version_id: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Skills list */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ApplicationSkillsList"];
                };
            };
            400: components["responses"]["400"];
            401: components["responses"]["401"];
            403: components["responses"]["403"];
            426: components["responses"]["ClientUpgradeRequired"];
        };
    };
    getApplication: {
        parameters: {
            query?: never;
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                application_id: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Application details with version summaries */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ApplicationDetail"];
                };
            };
            400: components["responses"]["InvalidClientVersion"];
            401: components["responses"]["401"];
            403: components["responses"]["403"];
            404: components["responses"]["404"];
            426: components["responses"]["ClientUpgradeRequired"];
        };
    };
    deleteApplication: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                application_id: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Deleted (no content); also returned when already absent */
            204: {
                headers: {
                    [name: string]: unknown;
                };
                content?: never;
            };
            400: components["responses"]["400"];
            401: components["responses"]["401"];
            403: components["responses"]["403"];
            404: components["responses"]["404"];
        };
    };
    editApplication: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                id: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["ApplicationUpdateRequest"];
            };
        };
        responses: {
            /** @description Updated application */
            201: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ApplicationUpdatedResponse"];
                };
            };
            400: components["responses"]["400"];
            401: components["responses"]["401"];
            403: components["responses"]["403"];
            404: components["responses"]["404"];
        };
    };
    listApplications: {
        parameters: {
            query?: {
                agents_type?: string;
                folder_id?: string;
                /** @description `true` adds `agent_subtree_tiers` and `max_agent_nesting_tiers` to every row, so a tool picker can disable an agent too deeply nested to attach (issue 3542). The attach itself is still checked by the relation write. */
                include_nesting_tiers?: boolean;
                /** @description Maximum number of items to return */
                limit?: components["parameters"]["Limit"];
                /** @description Number of items to skip before starting to collect results */
                offset?: components["parameters"]["Offset"];
                /** @description Narrows the list to agents the project owns (`own`), hired from the Marketplace as installed (`installed`) or that came from a fork (`forked`). The `facets.origins` counts ignore this filter. */
                origin?: string;
                /** @description `true` narrows the list to the agents or pipelines the caller pinned (the personal Pinned group, tenant/0249). Private to them. */
                pinned?: boolean;
                /** @description Search text (preferred over `search` by the handler). */
                query?: string;
                /** @description One of `created_at` (default), `updated_at`, `name`, `id`, `author`, `authors`, `likes`. */
                sort_by?: string;
                /** @description `desc` (default) or `asc`. */
                sort_order?: string;
                /** @description Narrows the list to agents in a publish state, `draft` or `published` (or both, comma-separated, which is no filter): the state each row reports in `status`. The `facets.statuses` counts ignore this filter. */
                status?: string;
                /** @description Comma-separated tag filter. Each entry matches a tag NAME or a tag ID. The entries combine with AND: a listed application carries every named tag on one of its versions. Blank entries are ignored (repos/applications.go splitTagFilter). */
                tags?: string;
                /** @description Keeps only installed and forked agents whose listing has a newer hireable version. The `facets.update_available` count ignores it. */
                update_available?: boolean;
            };
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Paginated application list */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ApplicationList"];
                };
            };
            400: components["responses"]["InvalidClientVersion"];
            401: components["responses"]["401"];
            403: components["responses"]["403"];
            426: components["responses"]["ClientUpgradeRequired"];
        };
    };
    createApplication: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["ApplicationCreateRequest"];
            };
        };
        responses: {
            /** @description Created application */
            201: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ApplicationCreatedResponse"];
                };
            };
            400: components["responses"]["400"];
            401: components["responses"]["401"];
            403: components["responses"]["403"];
            /** @description (RUN_CAP_ABOVE_TIER, RUN_CAP_INVALID) meta.run_caps raises a platform run cap or is not a valid cap; (OUTPUT_CONTRACT_INVALID) meta.output_contract or the output_contract of a pipeline LLM node is not a valid contract */
            422: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["RunCapRefusal"] | components["schemas"]["OutputContractRefusal"];
                };
            };
        };
    };
    uploadConversationAttachment: {
        parameters: {
            query?: never;
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                /** @description The conversation UUID. Any other text is refused with 400: the file is stored as `{conversation_uuid}/{file name}`. */
                conversation_id: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        requestBody: {
            content: {
                "multipart/form-data": {
                    /** @description Chunked upload only; 0-based. */
                    chunk_index?: number;
                    /** Format: binary */
                    file: string;
                    /** @description Chunked upload only; the same for every chunk of one file. */
                    file_id?: string;
                    /** @description Defaults to the part's file name; directory parts are stripped. */
                    file_name?: string;
                    /** @description Chunked upload only. */
                    total_chunks?: number;
                };
            };
        };
        responses: {
            /** @description The file is stored. */
            201: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ConversationAttachmentUploaded"][];
                };
            };
            /** @description A chunk was stored; send the next one. */
            202: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ConversationAttachmentChunkReceived"];
                };
            };
            400: components["responses"]["400"];
            401: components["responses"]["401"];
            403: components["responses"]["403"];
            /** @description The project's attachment bucket name is held by a bucket a person created; rename or delete that bucket. */
            409: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ErrorResponse"];
                };
            };
            426: components["responses"]["ClientUpgradeRequired"];
            500: components["responses"]["500"];
        };
    };
    downloadConversationAttachment: {
        parameters: {
            query?: never;
            header?: {
                "If-None-Match"?: string;
                Range?: string;
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                /** @description The conversation UUID (any other text is a 400), as in the attachment's `filepath`. */
                conversation_id: string;
                /** @description The file name: the last segment of the attachment's `filepath` (`/{bucket}/{conversation_uuid}/{name}`), percent-encoded. A name with a slash, a backslash, `..` or a control character is a 400. */
                name: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description The whole file. */
            200: {
                headers: {
                    "Content-Disposition"?: string;
                    ETag?: string;
                    [name: string]: unknown;
                };
                content: {
                    "application/octet-stream": string;
                };
            };
            /** @description The requested range. */
            206: {
                headers: {
                    "Content-Range"?: string;
                    [name: string]: unknown;
                };
                content: {
                    "application/octet-stream": string;
                };
            };
            /** @description Not modified (the `If-None-Match` ETag matches). */
            304: {
                headers: {
                    [name: string]: unknown;
                };
                content?: never;
            };
            /** @description A conversation id that is no GUID, an invalid file name, or an `X-Client-Version` that does not parse. */
            400: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ErrorResponse"];
                };
            };
            401: components["responses"]["401"];
            403: components["responses"]["403"];
            404: components["responses"]["404"];
            /** @description The range starts past the end of the file; `Content-Range` states its length. */
            416: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ErrorResponse"];
                };
            };
            426: components["responses"]["ClientUpgradeRequired"];
            500: components["responses"]["500"];
            /** @description A composition with no object store. */
            501: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ErrorResponse"];
                };
            };
        };
    };
    continueChatExecution: {
        parameters: {
            query: {
                execution_contract: "agent.continue.hitl.v1" | "agent.continue.authorization.v1" | "agent.continue.output-limit.v1" | "agent.continue.static.v1";
            };
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                /** @description The conversation UUID; must equal the body's `conversation_uuid`. */
                conversation_id: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["ChatContinueRequest"] & (components["schemas"]["StaticPipelineContinuationBody"] | components["schemas"]["ChatContinueRequest"]);
            };
        };
        responses: {
            /** @description The continuation was admitted or replayed. */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ChatExecutionStarted"] & (components["schemas"]["StaticPipelineContinuationReceipt"] | components["schemas"]["ChatExecutionStarted"]);
                };
            };
            /** @description A malformed request. */
            400: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ChatExecutionError"];
                };
            };
            401: components["responses"]["401"];
            403: components["responses"]["403"];
            /** @description The pause was already answered. */
            409: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ChatExecutionError"];
                };
            };
            /** @description The body is larger than 512 KiB. */
            413: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ChatExecutionError"];
                };
            };
            /** @description Content-Type is not application/json. */
            415: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ChatExecutionError"];
                };
            };
            /** @description `unsupported_agent_execution`: the fields do not fit the contract. */
            422: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ChatExecutionError"];
                };
            };
            426: components["responses"]["ClientUpgradeRequired"];
            500: components["responses"]["500"];
            /** @description Admission capacity is full; retry after `Retry-After`. */
            503: {
                headers: {
                    "Retry-After"?: string;
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ChatExecutionError"];
                };
            };
        };
    };
    archiveConversation: {
        parameters: {
            query?: never;
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                /** @description The conversation's id. */
                conversation_id: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description The conversation is archived in its project. */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["OkResponse"];
                };
            };
            400: components["responses"]["InvalidClientVersion"];
            401: components["responses"]["401"];
            403: components["responses"]["403"];
            404: components["responses"]["404"];
            426: components["responses"]["ClientUpgradeRequired"];
            500: components["responses"]["500"];
        };
    };
    unarchiveConversation: {
        parameters: {
            query?: never;
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                /** @description The conversation's id. */
                conversation_id: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description The archive is removed, or there was none. */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["OkResponse"];
                };
            };
            400: components["responses"]["InvalidClientVersion"];
            401: components["responses"]["401"];
            403: components["responses"]["403"];
            404: components["responses"]["404"];
            426: components["responses"]["ClientUpgradeRequired"];
            500: components["responses"]["500"];
        };
    };
    exportConversation: {
        parameters: {
            query?: {
                /** @description `md` (the default) is the readable document — a title, a short header block and one section per message. `json` is the faithful one, carrying every field the transcript read returns. `zip` (issue 3748) is `transcript.json` plus the conversation's attachments and agent-produced files, each under `attachments/<name>`; every message lists its files under `attachments` with that path, and `included: false` for a file the caller cannot be given. Only files in the conversation's own attachment space are added. The archive is streamed. A conversation with more than 200 files, or more than 256 MiB of files, is refused with 413 `export_too_large` before anything is sent. Any other value is a 400 rather than a silent fallback, because a client that asked for a format it did not get would save the wrong extension. */
                format?: "md" | "markdown" | "json" | "zip";
            };
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                /** @description The conversation's id. */
                conversation_id: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description The transcript document. `text/markdown` for `format=md`, `application/json` for `format=json`, `application/zip` for `format=zip`. */
            200: {
                headers: {
                    /** @description `attachment` plus the derived filename. Exposed to browser fetch through Access-Control-Expose-Headers, because the web client names the saved file from it. */
                    "Content-Disposition"?: string;
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ConversationExport"];
                    "application/zip": string;
                    "text/markdown": string;
                };
            };
            /** @description An unsupported format, or a conversation too long to export in one document. */
            400: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ErrorResponse"];
                };
            };
            401: components["responses"]["401"];
            403: components["responses"]["403"];
            404: components["responses"]["404"];
            /** @description `export_too_large`: `format=zip` and the conversation's files are more than 200 or more than 256 MiB. Nothing was sent; use `json` or `md` for the transcript alone. */
            413: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ErrorResponse"];
                };
            };
            426: components["responses"]["ClientUpgradeRequired"];
            500: components["responses"]["500"];
        };
    };
    forkConversation: {
        parameters: {
            query?: never;
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                /** @description The source conversation's id. */
                conversation_id: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        requestBody?: {
            content: {
                "application/json": components["schemas"]["ForkConversationRequest"];
            };
        };
        responses: {
            /** @description The new conversation, in the row shape of listConversations. `source`, `forked_from` and `forked_messages` are always present on this response. */
            201: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ConversationSummary"];
                };
            };
            /** @description A body that is not a JSON object, an invalid `name` (blank, longer than 256 characters or with a control character), a `message_id` that is not a string, an unknown `mode`, a rewind without `message_id`, an invalid `branch_summary` (or one on a plain fork), a `fork_id` that is not a UUID, or a native client version that does not parse (invalid_client_version). */
            400: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ErrorResponse"] | components["schemas"]["InvalidClientVersionError"];
                };
            };
            401: components["responses"]["401"];
            403: components["responses"]["403"];
            404: components["responses"]["404"];
            409: components["responses"]["409"];
            /** @description `fork_too_large`: the fork would copy more than 1000 message groups. Fork from an earlier message. */
            413: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ErrorResponse"];
                };
            };
            426: components["responses"]["ClientUpgradeRequired"];
            500: components["responses"]["500"];
        };
    };
    generateConversationName: {
        parameters: {
            query?: never;
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                /** @description The conversation's id. */
                conversation_id: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["GenerateConversationNameRequest"];
            };
        };
        responses: {
            /** @description The conversation's name now. */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["GeneratedConversationName"];
                };
            };
            /** @description A body without `expected_name`. */
            400: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ErrorResponse"];
                };
            };
            401: components["responses"]["401"];
            403: components["responses"]["403"];
            404: components["responses"]["404"];
            426: components["responses"]["ClientUpgradeRequired"];
            500: components["responses"]["500"];
            /** @description The model gave no title. The name is not changed. */
            502: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ErrorResponse"];
                };
            };
            /** @description No LLM gateway is configured. */
            503: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ErrorResponse"];
                };
            };
        };
    };
    markConversationRead: {
        parameters: {
            query?: never;
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                /** @description The conversation's id. */
                conversation_id: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        requestBody?: {
            content: {
                "application/json": components["schemas"]["MarkConversationReadRequest"];
            };
        };
        responses: {
            /** @description The caller's read marker. */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ConversationReadState"];
                };
            };
            /** @description A body that is not a JSON object, a `message_id` that is not a string or a number, or a native client version that does not parse (invalid_client_version). */
            400: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ErrorResponse"] | components["schemas"]["InvalidClientVersionError"];
                };
            };
            401: components["responses"]["401"];
            403: components["responses"]["403"];
            404: components["responses"]["404"];
            426: components["responses"]["ClientUpgradeRequired"];
            500: components["responses"]["500"];
        };
    };
    updateConversationSkillSettings: {
        parameters: {
            query?: never;
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                /** @description The conversation's id. */
                conversation_id: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["ConversationSkillSettings"];
            };
        };
        responses: {
            /** @description The setting as stored. */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ConversationSkillSettings"];
                };
            };
            /** @description A body that is not exactly {"model_skills": true|false}, or a native client version that does not parse (invalid_client_version). */
            400: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ErrorResponse"] | components["schemas"]["InvalidClientVersionError"];
                };
            };
            401: components["responses"]["401"];
            403: components["responses"]["403"];
            404: components["responses"]["404"];
            426: components["responses"]["ClientUpgradeRequired"];
            500: components["responses"]["500"];
        };
    };
    unpinConversationSkill: {
        parameters: {
            query?: never;
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                /** @description The conversation's id. */
                conversation_id: string;
                pin_id: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description The pin was removed. */
            204: {
                headers: {
                    [name: string]: unknown;
                };
                content?: never;
            };
            /** @description A pin id that is not a GUID, or a native client version that does not parse (invalid_client_version). */
            400: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ErrorResponse"] | components["schemas"]["InvalidClientVersionError"];
                };
            };
            401: components["responses"]["401"];
            403: components["responses"]["403"];
            404: components["responses"]["404"];
            426: components["responses"]["ClientUpgradeRequired"];
            500: components["responses"]["500"];
        };
    };
    listConversationSkills: {
        parameters: {
            query?: never;
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                /** @description The conversation's id. */
                conversation_id: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description The pins. */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ConversationSkillList"];
                };
            };
            /** @description A native client version that does not parse (invalid_client_version). */
            400: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ErrorResponse"] | components["schemas"]["InvalidClientVersionError"];
                };
            };
            401: components["responses"]["401"];
            403: components["responses"]["403"];
            404: components["responses"]["404"];
            426: components["responses"]["ClientUpgradeRequired"];
            500: components["responses"]["500"];
        };
    };
    pinConversationSkill: {
        parameters: {
            query?: never;
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                /** @description The conversation's id. */
                conversation_id: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["PinConversationSkillRequest"];
            };
        };
        responses: {
            /** @description The skill was pinned already; its pin. */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ConversationSkillPin"];
                };
            };
            /** @description The new pin. */
            201: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ConversationSkillPin"];
                };
            };
            /** @description A body that names neither one skill nor one listing version, or a native client version that does not parse (invalid_client_version). */
            400: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ErrorResponse"] | components["schemas"]["InvalidClientVersionError"];
                };
            };
            401: components["responses"]["401"];
            403: components["responses"]["403"];
            404: components["responses"]["404"];
            /** @description The conversation already holds five skills. */
            409: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ErrorResponse"];
                };
            };
            426: components["responses"]["ClientUpgradeRequired"];
            500: components["responses"]["500"];
        };
    };
    getConversation: {
        parameters: {
            query?: {
                editor_test_runs?: boolean;
                /** @description Embed this many message groups (0 or absent embeds none). */
                messages_limit?: number;
                messages_offset?: number;
                runs_limit?: number;
                runs_offset?: number;
                /** @description Order of the embedded groups, `asc` or `desc`. */
                sort_order?: string;
            };
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                /** @description The conversation's id. */
                conversation_id: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description The conversation. */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ConversationDetail"];
                };
            };
            400: components["responses"]["InvalidClientVersion"];
            401: components["responses"]["401"];
            403: components["responses"]["403"];
            404: components["responses"]["404"];
            426: components["responses"]["ClientUpgradeRequired"];
            500: components["responses"]["500"];
        };
    };
    updateConversation: {
        parameters: {
            query?: never;
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                /** @description The conversation's id. */
                conversation_id: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["UpdateConversationRequest"];
            };
        };
        responses: {
            /** @description The updated conversation. */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["UpdatedConversation"];
                };
            };
            /** @description A body that is not a JSON object, an invalid `name` or `instructions`, a privacy change only the author may make, or a native client version that does not parse (invalid_client_version). */
            400: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ErrorResponse"] | components["schemas"]["InvalidClientVersionError"];
                };
            };
            401: components["responses"]["401"];
            403: components["responses"]["403"];
            404: components["responses"]["404"];
            426: components["responses"]["ClientUpgradeRequired"];
            500: components["responses"]["500"];
        };
    };
    deleteConversation: {
        parameters: {
            query?: never;
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                /** @description The conversation's id. */
                conversation_id: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Deleted. */
            204: {
                headers: {
                    [name: string]: unknown;
                };
                content?: never;
            };
            400: components["responses"]["InvalidClientVersion"];
            401: components["responses"]["401"];
            403: components["responses"]["403"];
            404: components["responses"]["404"];
            426: components["responses"]["ClientUpgradeRequired"];
            500: components["responses"]["500"];
        };
    };
    listConversations: {
        parameters: {
            query?: {
                /** @description Client contract 1.10. The project's archived conversations (archiveConversation): `exclude` (the default; absent or any other value means `exclude`) leaves them out, `only` lists only them, and `include` lists both. In delta mode (`changes_since`) the value narrows `total` and every page of a full sync (`changes_since` empty or `0`, then the `next_cursor` of each page while `has_more`): the rows stamped before the full sync started. A row that changed during the full sync, and the rows of every later delta, are NOT narrowed by it: an archive or unarchive re-delivers the row with its new `is_archived`, and the client keeps the rows that match its list and drops the others. A client at contract 1.10 or later sends `archived` on every delta call, `exclude` included. A delta call without `archived` gets the shape a client before 1.10 reads: an archived conversation is an `access_lost` tombstone (with the archive time as `deleted_at`) and not a row, and an unarchived conversation is a row again. These tombstones count against the rows' `limit`. */
                archived?: string;
                /** @description Incremental sync (ADR-0025 WP6). Absent: the legacy page, unchanged. Empty or `0`: a full sync from the beginning in delta shape. Otherwise the opaque `next_cursor` of a previous delta of THIS list — the same project and the same `source`, `entity_name`, `entity_meta_id`, `mine`, `hidden` and `archived` values (an absent `archived` and `exclude` are the same list); a cursor from another list is a 400. Rows come oldest change first. Losing access to the whole project is not a tombstone: the client sees 403 and drops that project's cache. */
                changes_since?: string;
                /** @description The participant entity's id, paired with entity_name. */
                entity_meta_id?: string;
                /** @description `application` (agents and pipelines) or `toolkit` (toolkits and MCP connections). */
                entity_name?: string;
                /** @description `only` inverts the default hidden-conversation exclusion; any other value keeps the default. */
                hidden?: string;
                /** @description Page size, at most 100. In delta mode the default is 100, and rows and tombstones are each bounded by it. */
                limit?: number;
                mine?: boolean;
                /** @description Legacy paging only; ignored with `changes_since`. */
                offset?: number;
                /** @description Filter by `chat_conversations.source`. Values written by the platform include `deepwiki` (the DeepWiki chat drawer) and `inventory` (the Inventory Ask panel, issue 3973); both are hidden conversations with a `toolkit` participant, listed with `entity_name=toolkit&entity_meta_id=<toolkit id>&hidden=only&mine=true`. */
                source?: string;
                /** @description Client contract 1.147, the run history's trigger filter. How the run was started: `chat_message` (a person sent a message, the Test chat included), `schedule` (a pipeline schedule fired) or `webhook` (an inbound trigger fired). A value that is none of the three answers 400. Together with `entity_name` and `entity_meta_id` the filter also finds the runs a schedule or a webhook started for that entity: those conversations name their pipeline in their participant, not in `meta.single_participant`. `total` counts only the matches. Part of a delta list's identity, like `source`. */
                trigger?: "chat_message" | "schedule" | "webhook";
                /** @description Client contract 1.147, the run history's version filter: only the conversations of that saved version of the entity (the version a Test context was made on, or the version a schedule or a webhook pinned, or the version the conversation's participant runs). A value that is not a positive whole number answers 400. `total` counts only the matches. Part of a delta list's identity, like `source`. */
                version_id?: string;
            };
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description The matching conversations, newest first; with `changes_since`, the conversations changed since the cursor, oldest change first, plus tombstones and the next cursor. */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ConversationListing"];
                };
            };
            /** @description `changes_since` is not a cursor this list issued, or `limit` is not a positive integer (SyncCursorError); or, for a native client, `X-Client-Version` does not parse (InvalidClientVersionError). */
            400: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["SyncCursorError"] | components["schemas"]["InvalidClientVersionError"];
                };
            };
            401: components["responses"]["401"];
            403: components["responses"]["403"];
            410: components["responses"]["SyncCursorExpired"];
            426: components["responses"]["ClientUpgradeRequired"];
            500: components["responses"]["500"];
        };
    };
    createConversation: {
        parameters: {
            query?: never;
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["ConversationCreateRequest"];
            };
        };
        responses: {
            /** @description The created conversation. */
            201: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["CreatedConversation"];
                };
            };
            400: components["responses"]["400"];
            401: components["responses"]["401"];
            403: components["responses"]["403"];
            426: components["responses"]["ClientUpgradeRequired"];
            500: components["responses"]["500"];
        };
    };
    getDelegationGrant: {
        parameters: {
            query?: never;
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                /** @description The caller agent or pipeline of the edge. A grant of another agent answers 404. */
                application_id: string;
                grant_id: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description The grant. */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["DelegationGrant"];
                };
            };
            400: components["responses"]["400"];
            401: components["responses"]["401"];
            403: components["responses"]["403"];
            404: components["responses"]["404"];
            426: components["responses"]["ClientUpgradeRequired"];
            500: components["responses"]["500"];
        };
    };
    revokeDelegationGrant: {
        parameters: {
            query?: never;
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                /** @description The caller agent or pipeline of the edge. A grant of another agent answers 404. */
                application_id: string;
                grant_id: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description The revoked grant. */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["DelegationGrant"];
                };
            };
            400: components["responses"]["400"];
            401: components["responses"]["401"];
            403: components["responses"]["403"];
            404: components["responses"]["404"];
            /** @description The grant is not active. */
            409: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ErrorResponse"];
                };
            };
            426: components["responses"]["ClientUpgradeRequired"];
            500: components["responses"]["500"];
        };
    };
    approveDelegationGrant: {
        parameters: {
            query?: never;
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                /** @description The caller agent or pipeline of the edge. */
                application_id: string;
                grant_id: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        requestBody?: {
            content: {
                "application/json": components["schemas"]["ApproveDelegationGrantRequest"];
            };
        };
        responses: {
            /** @description The approved grant. */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["DelegationGrant"];
                };
            };
            /** @description Nothing is left to approve, or the body is malformed. */
            400: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ErrorResponse"];
                };
            };
            401: components["responses"]["401"];
            403: components["responses"]["403"];
            404: components["responses"]["404"];
            /** @description The grant is neither pending nor stale, or it is governed and is approved through its change request. */
            409: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["DelegationGovernedError"];
                };
            };
            426: components["responses"]["ClientUpgradeRequired"];
            500: components["responses"]["500"];
        };
    };
    listDelegationGrants: {
        parameters: {
            query?: {
                /** @description `true` includes superseded and revoked grants. */
                history?: boolean;
            };
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                /** @description The caller agent or pipeline Y of the edges, the one whose editors approve. */
                application_id: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description The grants of the agent's edges, newest first. */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["DelegationGrantList"];
                };
            };
            400: components["responses"]["400"];
            401: components["responses"]["401"];
            403: components["responses"]["403"];
            404: components["responses"]["404"];
            426: components["responses"]["ClientUpgradeRequired"];
            500: components["responses"]["500"];
        };
    };
    previewDelegationGrant: {
        parameters: {
            query: {
                callee_application_id: string;
                callee_version_id: string;
                /** @description `sub_agent`, `agent_tool`, `pipeline_child` or `pipeline_node`. */
                edge_kind: string;
            };
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                /** @description The caller agent or pipeline Y of the edge. */
                application_id: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description The preview. */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["DelegationPreview"];
                };
            };
            400: components["responses"]["400"];
            401: components["responses"]["401"];
            403: components["responses"]["403"];
            404: components["responses"]["404"];
            426: components["responses"]["ClientUpgradeRequired"];
            500: components["responses"]["500"];
        };
    };
    generateApplicationDraftStream: {
        parameters: {
            query?: never;
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["GenerateApplicationDraftStreamRequest"];
            };
        };
        responses: {
            /** @description The draft stream. */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    /**
                     * @example event: draft.token
                     *     data: {"text":"{\"name\": \"Inci"}
                     *
                     *     event: draft.complete
                     *     data: {"name":"Incident Triager","description":"Sorts incidents.","instructions":"Assign a severity.","welcome_message":"","conversation_starters":[],"suggested_toolkits":[],"suggested_mcp":[],"suggested_pipelines":[],"suggested_agents":[],"suggested_skills":[]}
                     */
                    "text/event-stream": string;
                };
            };
            400: components["responses"]["400"];
            401: components["responses"]["401"];
            403: components["responses"]["403"];
            /** @description The request body is above the 1 MiB bound. */
            413: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ErrorResponse"];
                };
            };
            426: components["responses"]["ClientUpgradeRequired"];
            500: components["responses"]["500"];
            /** @description No completion backend is composed because LLM_GATEWAY_URL is empty. */
            503: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["PredictLLMUnavailableResponse"];
                };
            };
        };
    };
    listRunGuardrailNotices: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
                /** @description The run (execution) id. */
                run_id: components["parameters"]["RunStepRunId"];
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description The run's guardrail notices */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["RunGuardrailNotices"];
                };
            };
            400: components["responses"]["400"];
            401: components["responses"]["401"];
            403: components["responses"]["403"];
            500: components["responses"]["500"];
        };
    };
    getMarketplaceFeedback: {
        parameters: {
            query?: {
                /** @description `review`, `workforce_report` or `signal`. */
                kind?: string;
                limit?: number;
                offset?: number;
                version_id?: string;
            };
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                listing_id: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description The feedback */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["MarketplaceFeedback"];
                };
            };
            400: components["responses"]["400"];
            401: components["responses"]["401"];
            403: components["responses"]["403"];
            404: components["responses"]["404"];
            426: components["responses"]["ClientUpgradeRequired"];
        };
    };
    searchMarketplaceListings: {
        parameters: {
            query?: {
                /** @description Comma-separated categories. */
                category?: string;
                /** @description The public catalogue agent or skill id. The old `?agentId=` links use it to find their listing. */
                entity_id?: string;
                /** @description Keep only listings an administrator features. */
                featured?: boolean;
                /** @description Keep only listings the project has hired or added. */
                hired_here?: boolean;
                /** @description `agent`, `skill` or `team`. Absent keeps all three. */
                kind?: string;
                /** @description Maximum number of items to return */
                limit?: components["parameters"]["Limit"];
                /** @description The highest risk tier to show (low, medium, high, critical). */
                max_tier?: string;
                min_rating?: number;
                /** @description Number of items to skip before starting to collect results */
                offset?: components["parameters"]["Offset"];
                publisher_id?: string;
                /** @description Words matched against the name, description and soul summary. */
                query?: string;
                /** @description Comma-separated toolkit or MCP types; a listing needs one of them. */
                requires?: string;
                /** @description `relevance` (default), `hires`, `likes` (agents and skills together), `rating`, `newest` or `name`. */
                sort?: string;
                /** @description Comma-separated tags; a listing needs one of them. */
                tag?: string;
            };
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description A page of listings with the facet counts */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    /**
                     * @example {
                     *       "rows": [
                     *         {
                     *           "id": "00000000-0000-4000-8000-007000000007",
                     *           "kind": "agent",
                     *           "entity_id": "1732b557-827c-4275-aef7-b38615fe7963",
                     *           "name": "Changelog Writer",
                     *           "description": "Drafts release notes from merged pull requests.",
                     *           "category": "Development",
                     *           "tags": [
                     *             "github",
                     *             "release"
                     *           ],
                     *           "publisher": {
                     *             "id": "00000000-0000-4000-8000-001000000003",
                     *             "name": "Dana Owner"
                     *           },
                     *           "tier": "medium",
                     *           "current_version": {
                     *             "id": "a62696f1-c4a4-457d-8cc0-e55fe1d0962b",
                     *             "name": "v2.3",
                     *             "published_at": "2026-10-30T09:00:00Z"
                     *           },
                     *           "hires": 120,
                     *           "rating_avg": null,
                     *           "rating_count": 0,
                     *           "likes": 31,
                     *           "is_liked": false,
                     *           "featured": true,
                     *           "required_types": [
                     *             "github"
                     *           ],
                     *           "has_write_tools": true,
                     *           "state": "listed",
                     *           "hired": []
                     *         }
                     *       ],
                     *       "total": 1,
                     *       "facets": {
                     *         "kinds": [
                     *           {
                     *             "value": "agent",
                     *             "label": "Agents",
                     *             "count": 1
                     *           }
                     *         ],
                     *         "categories": [
                     *           {
                     *             "value": "Development",
                     *             "label": "Development",
                     *             "count": 1
                     *           }
                     *         ],
                     *         "tags": [
                     *           {
                     *             "value": "github",
                     *             "label": "github",
                     *             "count": 1
                     *           }
                     *         ],
                     *         "publishers": [
                     *           {
                     *             "value": "3",
                     *             "label": "Dana Owner",
                     *             "count": 1
                     *           }
                     *         ],
                     *         "tiers": [
                     *           {
                     *             "value": "medium",
                     *             "label": "medium",
                     *             "count": 1
                     *           }
                     *         ],
                     *         "required_types": [
                     *           {
                     *             "value": "github",
                     *             "label": "github",
                     *             "count": 1
                     *           }
                     *         ],
                     *         "hired_here": 0
                     *       }
                     *     }
                     */
                    "application/json": components["schemas"]["MarketplaceListingPage"];
                };
            };
            400: components["responses"]["400"];
            401: components["responses"]["401"];
            403: components["responses"]["403"];
            426: components["responses"]["ClientUpgradeRequired"];
        };
    };
    listMemories: {
        parameters: {
            query?: {
                /** @description Case-insensitive substring filter over content and tags. */
                q?: string;
            };
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description The caller's own memories in this project. */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["MemoryEntryList"];
                };
            };
            400: components["responses"]["InvalidClientVersion"];
            401: components["responses"]["401"];
            403: components["responses"]["403"];
            426: components["responses"]["ClientUpgradeRequired"];
            500: components["responses"]["500"];
        };
    };
    createMemory: {
        parameters: {
            query?: never;
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["MemoryEntryWriteRequest"];
            };
        };
        responses: {
            /** @description The created memory. */
            201: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["MemoryEntry"];
                };
            };
            /** @description content was blank or exceeded the length limit, or tags exceeded their limits. */
            400: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ErrorResponse"];
                };
            };
            401: components["responses"]["401"];
            403: components["responses"]["403"];
            426: components["responses"]["ClientUpgradeRequired"];
            500: components["responses"]["500"];
        };
    };
    clearMemories: {
        parameters: {
            query?: never;
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description How many memories were removed. */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": {
                        removed: number;
                    };
                };
            };
            400: components["responses"]["InvalidClientVersion"];
            401: components["responses"]["401"];
            403: components["responses"]["403"];
            426: components["responses"]["ClientUpgradeRequired"];
            500: components["responses"]["500"];
        };
    };
    deleteMemory: {
        parameters: {
            query?: never;
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                memory_id: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Deleted (or already absent). */
            204: {
                headers: {
                    [name: string]: unknown;
                };
                content?: never;
            };
            400: components["responses"]["InvalidClientVersion"];
            401: components["responses"]["401"];
            403: components["responses"]["403"];
            426: components["responses"]["ClientUpgradeRequired"];
            500: components["responses"]["500"];
        };
    };
    getMessageFeedback: {
        parameters: {
            query?: never;
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                /** @description The message-GROUP uuid — the same `{messageID}` GetMessage and DeleteMessage share (internal/api/v2/conversations/handler.go). */
                message_id: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Feedback summary for the message. */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["MessageFeedbackSummary"];
                };
            };
            400: components["responses"]["InvalidClientVersion"];
            401: components["responses"]["401"];
            403: components["responses"]["403"];
            404: components["responses"]["404"];
            426: components["responses"]["ClientUpgradeRequired"];
            500: components["responses"]["500"];
        };
    };
    setMessageFeedback: {
        parameters: {
            query?: never;
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                /** @description The message-GROUP uuid — the same `{messageID}` GetMessage and DeleteMessage share (internal/api/v2/conversations/handler.go). */
                message_id: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["MessageFeedbackRequest"];
            };
        };
        responses: {
            /** @description Feedback recorded; the updated summary. */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["MessageFeedbackSummary"];
                };
            };
            /** @description rating was not 1 or -1, or the comment exceeded the length limit. */
            400: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ErrorResponse"];
                };
            };
            401: components["responses"]["401"];
            403: components["responses"]["403"];
            /** @description No such message in this project. */
            404: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ErrorResponse"];
                };
            };
            426: components["responses"]["ClientUpgradeRequired"];
            500: components["responses"]["500"];
        };
    };
    deleteMessageFeedback: {
        parameters: {
            query?: never;
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                /** @description The message-GROUP uuid — the same `{messageID}` GetMessage and DeleteMessage share (internal/api/v2/conversations/handler.go). */
                message_id: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Feedback retracted; the updated summary. */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["MessageFeedbackSummary"];
                };
            };
            400: components["responses"]["InvalidClientVersion"];
            401: components["responses"]["401"];
            403: components["responses"]["403"];
            404: components["responses"]["404"];
            426: components["responses"]["ClientUpgradeRequired"];
            500: components["responses"]["500"];
        };
    };
    getMessageTrace: {
        parameters: {
            query: {
                /** @description Original client generation. All three identity fields are required together and are checked in the trace read snapshot. */
                execution_generation?: string;
                /** @description Original admitted execution. Supply with execution_generation, response_message_id and message_group_id. Mismatched or superseded identity returns no trace. */
                execution_id?: string;
                /** @description The owning message group, from the trace-list row. */
                message_group_id: string;
                /** @description Original response UUID. The execution binding must belong to the authenticated actor and exact project. Ordinary callers may omit all identity fields. */
                response_message_id?: string;
            };
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
                step_id: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description The full trace step. */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["MessageTraceStepDetail"];
                };
            };
            /** @description message_group_id was missing or not a GUID. */
            400: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ErrorResponse"];
                };
            };
            401: components["responses"]["401"];
            403: components["responses"]["403"];
            /** @description No such step within that message group. */
            404: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ErrorResponse"];
                };
            };
            426: components["responses"]["ClientUpgradeRequired"];
            500: components["responses"]["500"];
        };
    };
    listMessageTraces: {
        parameters: {
            query?: {
                /** @description Original client generation. All three identity fields are required together and are checked in the trace read snapshot. */
                execution_generation?: string;
                /** @description Original admitted execution. Supply with execution_generation, response_message_id and message_group_id. Mismatched or superseded identity returns no trace. */
                execution_id?: string;
                include_total?: boolean;
                /** @description Filter by step kind. Allowed values are `tool_call` and `thinking_step`; anything else is a 400 rather than an empty page. */
                kind?: string;
                limit?: number;
                /** @description Scope to a single message group. A value that is not a GUID is a 400 rather than an ignored filter — dropping it would return the whole conversation to a caller that asked for one message. Omit the parameter to ask for the whole conversation. */
                message_group_id?: string;
                /** @description Comma-separated ids of the loaded message groups, at most 200. Duplicates are collapsed; a member that is no GUID is a 400. */
                message_group_ids?: string;
                offset?: number;
                /** @description Original response UUID. The execution binding must belong to the authenticated actor and exact project. Ordinary callers may omit all identity fields. */
                response_message_id?: string;
            };
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                conversation_id: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Trace steps for the conversation. */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["MessageTraceListing"];
                };
            };
            /** @description An unsupported kind, a malformed message_group_id, or a malformed message-group id list. */
            400: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ErrorResponse"];
                };
            };
            401: components["responses"]["401"];
            403: components["responses"]["403"];
            426: components["responses"]["ClientUpgradeRequired"];
            500: components["responses"]["500"];
        };
    };
    listConversationMessages: {
        parameters: {
            query?: {
                /** @description Incremental sync (ADR-0025 WP6), as on listConversations. Empty or `0` is a full sync; otherwise the `next_cursor` of a previous delta of THIS conversation's transcript. */
                changes_since?: string;
                /** @description Page size, at most 100 (default 10; 100 in delta mode, for rows and tombstones each). */
                limit?: number;
                offset?: number;
                /** @description Legacy alias, converted through `limit`; `offset` wins when both are sent. */
                page?: number;
                /** @description Legacy alias of `limit`; `limit` wins. */
                page_size?: number;
                /** @description Literal (not wildcard) text search over message text. */
                query?: string;
                sort_by?: string;
                /** @description Only `asc` flips the default `desc`. */
                sort_order?: string;
            };
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                /** @description The conversation. On a send it must equal the body's `conversation_uuid`. */
                conversation_id: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description The transcript page or delta. */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ConversationMessageListing"];
                };
            };
            /** @description `changes_since` is not a cursor this list issued, or `limit` is not a positive integer (SyncCursorError); or, for a native client, `X-Client-Version` does not parse (InvalidClientVersionError). */
            400: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["SyncCursorError"] | components["schemas"]["InvalidClientVersionError"];
                };
            };
            401: components["responses"]["401"];
            403: components["responses"]["403"];
            404: components["responses"]["404"];
            410: components["responses"]["SyncCursorExpired"];
            426: components["responses"]["ClientUpgradeRequired"];
            500: components["responses"]["500"];
        };
    };
    sendChatMessage: {
        parameters: {
            query: {
                execution_contract: "agent.execute.application.v1" | "agent.execute.adhoc.v1";
            };
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                /** @description The conversation. On a send it must equal the body's `conversation_uuid`. */
                conversation_id: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["ChatSendRequest"];
            };
        };
        responses: {
            /** @description The turn was admitted (`created` true) or replayed (`created` false). */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ChatExecutionStarted"];
                };
            };
            /** @description Client contract 1.53. The message was for people alone: it is stored (`created` true) or was already stored (`created` false) and no turn was started. */
            201: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ChatMessagePosted"];
                };
            };
            /** @description A malformed request, path/body mismatch, an invalid UUID, a bad mention or attachment list. */
            400: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ChatExecutionError"];
                };
            };
            401: components["responses"]["401"];
            /** @description No permission to send in this project, or (`project_skills_forbidden`) the body picks project skills and the caller may not read the project's skills. */
            403: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ChatExecutionError"];
                };
            };
            /** @description `project_skill_unknown`: a picked project skill does not exist in this project or is hidden from the caller. */
            404: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ChatExecutionError"];
                };
            };
            /** @description The `question_id` was already used with a different body. */
            409: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ChatExecutionError"];
                };
            };
            /** @description The body is larger than 512 KiB. */
            413: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ChatExecutionError"];
                };
            };
            /** @description Content-Type is not application/json. */
            415: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ChatExecutionError"];
                };
            };
            /** @description `unsupported_agent_execution`: this turn cannot run on the current execution path; or `agent_target_required`: an `agent.execute.adhoc.v1` start with no `participant_id` in a conversation that holds more than one agent (pick the agent, or name the model participant explicitly); or a refused skill pick: `project_skills_limit` (more than five skills named in the message; pinned skills do not count), `project_skills_too_large` (more than 64 KiB of skill instructions) or `project_skill_name_conflict` (a picked skill shares its name with a different skill of the agent); or `unattended_grant_refused` (client contract 1.30) with `reason`, `field` and `tool`. */
            422: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ChatExecutionError"];
                };
            };
            426: components["responses"]["ClientUpgradeRequired"];
            500: components["responses"]["500"];
            /** @description Admission capacity is full; retry after `Retry-After` with the SAME `question_id`. */
            503: {
                headers: {
                    "Retry-After"?: string;
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ChatExecutionError"];
                };
            };
        };
    };
    listParticipantCandidates: {
        parameters: {
            query?: {
                /** @description The previous page's `next_cursor`. */
                cursor?: string;
                limit?: number;
                /** @description Case-insensitive substring of the name or the e-mail. */
                q?: string;
                /** @description The candidate kind. Only `user` is served; it is the default. */
                type?: string;
            };
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                /** @description The conversation's id. */
                conversation_id: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description One page of candidates. */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ParticipantCandidatesPage"];
                };
            };
            /** @description A `type` other than `user`, a `q` over 100 characters, a `limit` out of range, a cursor this list did not issue, or an `X-Client-Version` that does not parse. */
            400: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ErrorResponse"];
                };
            };
            401: components["responses"]["401"];
            403: components["responses"]["403"];
            404: components["responses"]["404"];
            426: components["responses"]["ClientUpgradeRequired"];
            500: components["responses"]["500"];
            /** @description A composition without a database; there are no members to list. */
            501: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ErrorResponse"];
                };
            };
        };
    };
    deleteConversationParticipant: {
        parameters: {
            query?: never;
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                /** @description The conversation's id. */
                conversation_id: string;
                /** @description The participant row id (`ConversationParticipant.id`), not the entity id. */
                participant_id: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Removed. */
            204: {
                headers: {
                    [name: string]: unknown;
                };
                content?: never;
            };
            /** @description The participant is the conversation's author, or an `X-Client-Version` that does not parse. */
            400: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ErrorResponse"];
                };
            };
            401: components["responses"]["401"];
            403: components["responses"]["403"];
            404: components["responses"]["404"];
            426: components["responses"]["ClientUpgradeRequired"];
            500: components["responses"]["500"];
        };
    };
    addConversationParticipants: {
        parameters: {
            query?: never;
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                /** @description The conversation's id. */
                conversation_id: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["ConversationParticipantCreate"] | components["schemas"]["ConversationParticipantCreate"][];
            };
        };
        responses: {
            /** @description The participant rows of this request, in request order. */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ConversationParticipant"][];
                };
            };
            /** @description A malformed body, an unknown kind, a missing required key, more than 100 participants, or an `X-Client-Version` that does not parse. */
            400: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ErrorResponse"];
                };
            };
            401: components["responses"]["401"];
            403: components["responses"]["403"];
            404: components["responses"]["404"];
            426: components["responses"]["ClientUpgradeRequired"];
            500: components["responses"]["500"];
        };
    };
    getPublicApplication: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                application_id: string;
                version_name: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Published application detail */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["PublicApplicationDetail"];
                };
            };
            404: components["responses"]["404"];
        };
    };
    listPublicApplications: {
        parameters: {
            query?: {
                /**
                 * @description One of `all`, `classic` or `pipeline`. `pipeline` keeps only pipeline agents, `classic` keeps everything else, `all` (the default) keeps both. Any other value is refused with 400.
                 *     The allowed set is stated here rather than as an OpenAPI `enum` on purpose: an `enum` of `asc`/`desc` on a second operation makes oapi-codegen rename the FIRST operation's generated constants, which turns a two-parameter spec addition into a repository-wide generated diff. The handler's own allowlist (public_applications.go) is the enforcement point.
                 */
                agents_type?: string;
                /** @description Marketplace category filter, matched against the published version's `meta.category`. The value `Other` also takes in every agent with no category at all. */
                category?: string;
                /** @description Maximum number of items to return */
                limit?: components["parameters"]["Limit"];
                /** @description Keep only the applications the CALLER has liked. A request with no user identity answers no rows rather than the generic list. */
                my_liked?: boolean;
                /** @description Number of items to skip before starting to collect results */
                offset?: components["parameters"]["Offset"];
                /** @description Case-insensitive substring search over the application name and description. */
                query?: string;
                /** @description Sort key — one of `id`, `name`, `created_at` or `likes`. Ties break on the application id descending, so paging stays stable. Any other value is refused with 400. */
                sort_by?: string;
                /** @description `asc` or `desc`. Any other value is refused with 400. */
                sort_order?: string;
                /** @description Comma-separated version statuses (published, draft, on_moderation, rejected, embedded). The catalogue only holds published versions, so this narrows that set; a list without `published` answers no rows. */
                statuses?: string;
            };
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Published applications */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["PublicApplicationList"];
                };
            };
            /** @description A refused query parameter (`error: invalid_query_parameter`, with `param` and `msg`), or a native client version that does not parse (`error: invalid_client_version`). */
            400: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["InvalidQueryParameterError"];
                };
            };
            426: components["responses"]["ClientUpgradeRequired"];
        };
    };
    getRecommendations: {
        parameters: {
            query?: {
                /** @description Old-SPA parameter; accepted but not read. */
                days?: number;
                /** @description Maximum number of items to return */
                limit?: components["parameters"]["Limit"];
            };
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Recommended applications */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["RecommendationsResponse"];
                };
            };
            400: components["responses"]["InvalidClientVersion"];
            401: components["responses"]["401"];
            403: components["responses"]["403"];
            426: components["responses"]["ClientUpgradeRequired"];
        };
    };
    regenerateChatMessage: {
        parameters: {
            query: {
                execution_contract: "agent.regenerate.v1";
            };
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                /** @description The assistant answer to regenerate (its `id`, the send's `response_message_id`). */
                message_id: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["ChatRegenerateRequest"];
            };
        };
        responses: {
            /** @description The regeneration was admitted or replayed. */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ChatExecutionStarted"];
                };
            };
            /** @description A malformed request. */
            400: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ChatExecutionError"];
                };
            };
            401: components["responses"]["401"];
            403: components["responses"]["403"];
            /** @description `agent_regeneration_pending` (retry), or an idempotency conflict. */
            409: {
                headers: {
                    "Retry-After"?: string;
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ChatExecutionError"];
                };
            };
            /** @description The body is larger than 512 KiB. */
            413: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ChatExecutionError"];
                };
            };
            /** @description Content-Type is not application/json. */
            415: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ChatExecutionError"];
                };
            };
            /** @description `unsupported_agent_execution`. */
            422: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ChatExecutionError"];
                };
            };
            426: components["responses"]["ClientUpgradeRequired"];
            500: components["responses"]["500"];
            /** @description Admission capacity is full; retry after `Retry-After`. */
            503: {
                headers: {
                    "Retry-After"?: string;
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ChatExecutionError"];
                };
            };
        };
    };
    getProjectSecuritySignal: {
        parameters: {
            query?: never;
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
                /** @description The signal's event id (the `event_id` of its `elitea.audit.v1` envelope). Never a blocked-notice reference. An id the caller's partition does not hold answers 404. */
                signal_id: components["parameters"]["SecuritySignalId"];
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description The signal */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["SecuritySignalDetail"];
                };
            };
            400: components["responses"]["400"];
            401: components["responses"]["401"];
            403: components["responses"]["403"];
            /** @description No signal with this id in this project */
            404: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ErrorResponse"];
                };
            };
            426: components["responses"]["ClientUpgradeRequired"];
            /** @description The ledger cannot be read (no database) */
            503: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ErrorResponse"];
                };
            };
        };
    };
    listSkills: {
        parameters: {
            query?: {
                /** @description Maximum number of items to return */
                limit?: components["parameters"]["Limit"];
                /** @description Number of items to skip before starting to collect results */
                offset?: components["parameters"]["Offset"];
                /** @description Pagination parameter the handler actually reads. */
                page?: number;
                /** @description Pagination parameter the handler actually reads. */
                page_size?: number;
            };
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Skills list */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["SkillsList"];
                };
            };
            400: components["responses"]["InvalidClientVersion"];
            401: components["responses"]["401"];
            403: components["responses"]["403"];
            426: components["responses"]["ClientUpgradeRequired"];
        };
    };
    cancelChatExecution: {
        parameters: {
            query?: never;
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
                /** @description The running answer to stop (its `id`, the send's or the regeneration's `response_message_id`). */
                response_message_id: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Stopped, or already stopped by this caller. */
            204: {
                headers: {
                    [name: string]: unknown;
                };
                content?: never;
            };
            /** @description An invalid response message id, or a native client version that does not parse (InvalidClientVersionError). */
            400: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ErrorResponse"];
                };
            };
            401: components["responses"]["401"];
            403: components["responses"]["403"];
            /** @description The answer is not running, or this caller may not stop it. */
            409: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ErrorResponse"];
                };
            };
            426: components["responses"]["ClientUpgradeRequired"];
            /** @description The stop could not be recorded. Retry. */
            502: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ErrorResponse"];
                };
            };
            /** @description The stop timed out. Retry. */
            504: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ErrorResponse"];
                };
            };
        };
    };
    listChatExecutionSteering: {
        parameters: {
            query?: {
                /** @description Optional child subagent call or agent id filter. */
                target_call_id?: string;
            };
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
                /** @description The running answer to steer (its `id`, the send's or the regeneration's `response_message_id`). */
                response_message_id: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description The messages. */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    /**
                     * @example {
                     *       "items": [
                     *         {
                     *           "id": "7f0c3c9a-2d4e-4b8f-9a51-0d6c2f1e8b11",
                     *           "response_message_id": "3b9d2a40-7c55-4e1a-8f0b-6a2c9e4d1f20",
                     *           "author_id": "00000000-0000-4000-8000-001000000001",
                     *           "content": "Skip the tests for now and only fix the build.",
                     *           "state": "injected",
                     *           "revision": 1,
                     *           "queue_order": 41,
                     *           "created_at": "2026-10-26T10:15:02Z",
                     *           "updated_at": "2026-10-26T10:15:09Z",
                     *           "injected_at": "2026-10-26T10:15:09Z",
                     *           "message_id": "9a1e6b02-55c3-4d7e-b0f4-2e8c7d6a3b90"
                     *         }
                     *       ]
                     *     }
                     */
                    "application/json": components["schemas"]["SteeringMessageList"];
                };
            };
            /** @description An invalid id, or an `X-Client-Version` that does not parse. */
            400: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["SteeringError"];
                };
            };
            401: components["responses"]["401"];
            403: components["responses"]["403"];
            426: components["responses"]["ClientUpgradeRequired"];
            /** @description The messages could not be read. Retry. */
            502: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["SteeringError"];
                };
            };
            /** @description The request timed out. Retry (with the same key for a queue). */
            504: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ErrorResponse"];
                };
            };
        };
    };
    steerChatExecution: {
        parameters: {
            query?: never;
            header: {
                /** @description One key per intended message, repeated on every retry. */
                "Idempotency-Key": string;
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
                /** @description The running answer to steer (its `id`, the send's or the regeneration's `response_message_id`). */
                response_message_id: string;
            };
            cookie?: never;
        };
        requestBody: {
            content: {
                /**
                 * @example {
                 *       "content": "Skip the tests for now and only fix the build."
                 *     }
                 */
                "application/json": components["schemas"]["SteeringMessageRequest"];
            };
        };
        responses: {
            /** @description Queued (or the same message again for a retry with the same key). */
            202: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    /**
                     * @example {
                     *       "id": "7f0c3c9a-2d4e-4b8f-9a51-0d6c2f1e8b11",
                     *       "response_message_id": "3b9d2a40-7c55-4e1a-8f0b-6a2c9e4d1f20",
                     *       "author_id": "00000000-0000-4000-8000-001000000001",
                     *       "content": "Skip the tests for now and only fix the build.",
                     *       "state": "pending",
                     *       "revision": 1,
                     *       "queue_order": 41,
                     *       "created_at": "2026-10-26T10:15:02Z",
                     *       "updated_at": "2026-10-26T10:15:02Z",
                     *       "injected_at": null,
                     *       "message_id": null
                     *     }
                     */
                    "application/json": components["schemas"]["SteeringMessage"];
                };
            };
            /** @description An empty or too large `content` (`steering_invalid`), no valid `Idempotency-Key` (`idempotency_key_required`), an invalid id, or an `X-Client-Version` that does not parse. */
            400: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["SteeringError"];
                };
            };
            401: components["responses"]["401"];
            403: components["responses"]["403"];
            /** @description The turn is not running or is not this caller's conversation (`turn_not_running`), a pipeline turn (`steering_not_supported`), ten messages already wait (`steering_queue_full`), or the key was used with another content (`idempotency_conflict`). */
            409: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["SteeringError"];
                };
            };
            426: components["responses"]["ClientUpgradeRequired"];
            /** @description Too many queued messages (`rate_limited`). Retry after `retry_after_ms` in the body (the same wait as `Retry-After`, in milliseconds), with the same Idempotency-Key. */
            429: {
                headers: {
                    "Retry-After"?: string;
                    [name: string]: unknown;
                };
                content: {
                    /**
                     * @example {
                     *       "error": "rate_limited",
                     *       "message": "Too many steering messages. Retry after the interval in Retry-After.",
                     *       "retry_after_ms": 2000
                     *     }
                     */
                    "application/json": components["schemas"]["SteeringError"];
                };
            };
            /** @description The message could not be recorded. Retry with the same key. */
            502: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["SteeringError"];
                };
            };
            /** @description The request timed out. Retry (with the same key for a queue). */
            504: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ErrorResponse"];
                };
            };
        };
    };
    removeChatExecutionSteering: {
        parameters: {
            query?: never;
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
                /** @description The answer the steering message was queued against. */
                response_message_id: string;
                /** @description The steering message (its `id`). */
                steering_id: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Removed, or already removed. */
            204: {
                headers: {
                    [name: string]: unknown;
                };
                content?: never;
            };
            /** @description An invalid id, or an `X-Client-Version` that does not parse. */
            400: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["SteeringError"];
                };
            };
            401: components["responses"]["401"];
            403: components["responses"]["403"];
            /** @description No such message of this caller (`steering_not_found`). */
            404: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["SteeringError"];
                };
            };
            /** @description The message was already injected (`steering_not_pending`). */
            409: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["SteeringError"];
                };
            };
            426: components["responses"]["ClientUpgradeRequired"];
            /** @description The removal could not be recorded. Retry. */
            502: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["SteeringError"];
                };
            };
            /** @description The request timed out. Retry (with the same key for a queue). */
            504: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ErrorResponse"];
                };
            };
        };
    };
    updateChatExecutionSteering: {
        parameters: {
            query?: never;
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
                /** @description The answer the steering message was queued against. */
                response_message_id: string;
                /** @description The steering message (its `id`). */
                steering_id: string;
            };
            cookie?: never;
        };
        requestBody: {
            content: {
                /**
                 * @example {
                 *       "content": "Fix the build first, then run the unit tests."
                 *     }
                 */
                "application/json": components["schemas"]["SteeringMessageRequest"];
            };
        };
        responses: {
            /** @description The edited message. */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    /**
                     * @example {
                     *       "id": "7f0c3c9a-2d4e-4b8f-9a51-0d6c2f1e8b11",
                     *       "response_message_id": "3b9d2a40-7c55-4e1a-8f0b-6a2c9e4d1f20",
                     *       "author_id": "00000000-0000-4000-8000-001000000001",
                     *       "content": "Fix the build first, then run the unit tests.",
                     *       "state": "pending",
                     *       "revision": 2,
                     *       "queue_order": 41,
                     *       "created_at": "2026-10-26T10:15:02Z",
                     *       "updated_at": "2026-10-26T10:15:05Z",
                     *       "injected_at": null,
                     *       "message_id": null
                     *     }
                     */
                    "application/json": components["schemas"]["SteeringMessage"];
                };
            };
            /** @description An empty or too large `content` (`steering_invalid`), an invalid id, or an `X-Client-Version` that does not parse. */
            400: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["SteeringError"];
                };
            };
            401: components["responses"]["401"];
            403: components["responses"]["403"];
            /** @description No such message of this caller (`steering_not_found`). */
            404: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["SteeringError"];
                };
            };
            /** @description The message is no longer pending (`steering_not_pending`). */
            409: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["SteeringError"];
                };
            };
            426: components["responses"]["ClientUpgradeRequired"];
            /** @description The edit could not be recorded. Retry. */
            502: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["SteeringError"];
                };
            };
            /** @description The request timed out. Retry (with the same key for a queue). */
            504: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ErrorResponse"];
                };
            };
        };
    };
    handOffChatExecutionSteering: {
        parameters: {
            query?: never;
            header: {
                /** @description One key per hand-off, repeated on every retry. */
                "Idempotency-Key": string;
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
                /** @description The ended answer whose `turn_ended` messages are taken. */
                response_message_id: string;
            };
            cookie?: never;
        };
        requestBody: {
            content: {
                /**
                 * @example {
                 *       "question_id": "5c2e8f1a-3b7d-4e9c-a0f6-1d8b2c4e6a90"
                 *     }
                 */
                "application/json": {
                    /**
                     * Format: uuid
                     * @description The question id of the client's next send, which carries these texts.
                     */
                    question_id: string;
                };
            };
        };
        responses: {
            /** @description The messages this hand-off took (maybe none). */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    /**
                     * @example {
                     *       "items": [
                     *         {
                     *           "id": "7f0c3c9a-2d4e-4b8f-9a51-0d6c2f1e8b11",
                     *           "response_message_id": "3b9d2a40-7c55-4e1a-8f0b-6a2c9e4d1f20",
                     *           "author_id": "00000000-0000-4000-8000-001000000001",
                     *           "content": "Skip the tests for now and only fix the build.",
                     *           "state": "handed_off",
                     *           "revision": 1,
                     *           "queue_order": 41,
                     *           "created_at": "2026-10-26T10:15:02Z",
                     *           "updated_at": "2026-10-26T10:15:40Z",
                     *           "injected_at": null,
                     *           "message_id": null
                     *         }
                     *       ]
                     *     }
                     */
                    "application/json": components["schemas"]["SteeringMessageList"];
                };
            };
            /** @description An invalid id, a missing or malformed Idempotency-Key (`idempotency_key_required`), a body without a valid `question_id` (`steering_invalid`), or an `X-Client-Version` that does not parse. */
            400: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["SteeringError"];
                };
            };
            401: components["responses"]["401"];
            403: components["responses"]["403"];
            426: components["responses"]["ClientUpgradeRequired"];
            /** @description The hand-off could not be recorded. Retry with the same key. */
            502: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["SteeringError"];
                };
            };
            /** @description The request timed out. Retry with the same key. */
            504: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ErrorResponse"];
                };
            };
        };
    };
    getToolkit: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
                tool_id: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Toolkit instance */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ToolkitInstance"];
                };
            };
            401: components["responses"]["401"];
            403: components["responses"]["403"];
            404: components["responses"]["404"];
            500: components["responses"]["500"];
        };
    };
    listToolkitAvailableTools: {
        parameters: {
            query?: never;
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
                /** @description Saved toolkit ID in the authorized project. */
                toolkit_id: string;
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Available tool descriptions and argument schemas. */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": {
                        args_schemas: {
                            [key: string]: {
                                [key: string]: unknown;
                            };
                        };
                        tools: {
                            description: string;
                            name: string;
                        }[];
                    };
                };
            };
            400: components["responses"]["400"];
            401: components["responses"]["401"];
            403: components["responses"]["403"];
            404: components["responses"]["404"];
            /** @description The selected worker cannot construct this toolkit type. */
            422: {
                headers: {
                    [name: string]: unknown;
                };
                content?: never;
            };
            426: components["responses"]["ClientUpgradeRequired"];
            500: components["responses"]["500"];
            /** @description Discovery is unavailable or its durable run has not settled. */
            503: {
                headers: {
                    [name: string]: unknown;
                };
                content?: never;
            };
        };
    };
    listToolkitInstances: {
        parameters: {
            query?: {
                /** @description Maximum number of items to return */
                limit?: components["parameters"]["Limit"];
                /**
                 * @description `true` keeps MCP toolkits only, `false` drops them. A toolkit is an
                 *     MCP toolkit when its type is `mcp` or starts with `mcp_`, or its
                 *     `meta.mcp` is the boolean true (the web `isMcpToolkit` rule).
                 *     Absent means no MCP filter. Any other value returns 400.
                 *     A present `mcp` also excludes `application` rows.
                 */
                mcp?: boolean;
                /** @description Number of items to skip before starting to collect results */
                offset?: components["parameters"]["Offset"];
                /**
                 * @description Case-insensitive substring of the toolkit name or description.
                 *     The text is matched literally (`%`, `_` and `\` are not wildcards).
                 *     The server trims it; empty means no text filter. More than 128
                 *     characters returns 400.
                 */
                query?: string;
                /**
                 * @description Keeps the toolkits whose `type` is one of the values (repeat the
                 *     parameter, `type=wiki&type=deepwiki`). Matched exactly, in the
                 *     stored spelling, so a caller that wants a family names every
                 *     spelling (the legacy `deepwiki` as well as `wiki`). `total` is the
                 *     filtered total, so a paged caller reaches every match. At most 32
                 *     values and 64 characters each, else 400. Absent means no type
                 *     filter. Combines with `mcp` and `query` (client contract 1.65).
                 */
                type?: string[];
            };
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Toolkit instances */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ToolkitInstanceListResponse"];
                };
            };
            400: components["responses"]["InvalidClientVersion"];
            401: components["responses"]["401"];
            403: components["responses"]["403"];
            426: components["responses"]["ClientUpgradeRequired"];
            500: components["responses"]["500"];
        };
    };
    getProjectUsage: {
        parameters: {
            query?: {
                scope?: "project" | "user";
            };
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Usage and budget state for the requested scope */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["UsageReport"];
                };
            };
            /** @description scope was neither 'project' nor 'user'. */
            400: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ErrorResponse"];
                };
            };
            401: components["responses"]["401"];
            403: components["responses"]["403"];
            426: components["responses"]["ClientUpgradeRequired"];
            500: components["responses"]["500"];
        };
    };
    setWorkspaceHandoffPullRequestCredential: {
        parameters: {
            query?: never;
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                /** @description The Local work thread's conversation UUID, lowercase canonical. */
                conversation_uuid: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["WorkspaceHandoffPullRequestCredentialUpdate"];
            };
        };
        responses: {
            /** @description The choice is stored. */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["WorkspaceHandoffPullRequestCredential"];
                };
            };
            /** @description A malformed body (`invalid_handoff`), or an `X-Client-Version` that does not parse. */
            400: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["WorkspaceHandoffError"] | components["schemas"]["InvalidClientVersionError"];
                };
            };
            401: components["responses"]["401"];
            /** @description No project permission, or `pull_requests_disabled`: the policy does not allow pull requests from the cloud. */
            403: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["WorkspaceHandoffError"];
                };
            };
            /** @description No such thread or handoff for this caller (`handoff_not_found`). */
            404: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["WorkspaceHandoffError"];
                };
            };
            /** @description `handoff_not_in_cloud` (the thread is back on the desktop) or `handoff_erased` (the cloud copy was erased). */
            409: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["WorkspaceHandoffError"];
                };
            };
            /** @description `invalid_handoff` (no `credential` key, or not a reference) or `pull_request_credential_invalid` (not a configuration of that type the caller can use). */
            422: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["WorkspaceHandoffError"];
                };
            };
            426: components["responses"]["ClientUpgradeRequired"];
            500: components["responses"]["500"];
            /** @description A dependency is unavailable, or the deployment cannot store a credential (`handoff_unavailable`); retry with the same body. */
            503: {
                headers: {
                    "Retry-After"?: string;
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["WorkspaceHandoffError"];
                };
            };
        };
    };
    requestWorkspaceHandoffReclaim: {
        parameters: {
            query?: never;
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                /** @description The Local work thread's conversation UUID, lowercase canonical. */
                conversation_uuid: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description The notification is sent. */
            202: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["WorkspaceHandoffEmpty"];
                };
            };
            /** @description A malformed body (`invalid_handoff`), or an `X-Client-Version` that does not parse. */
            400: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["WorkspaceHandoffError"] | components["schemas"]["InvalidClientVersionError"];
                };
            };
            401: components["responses"]["401"];
            /** @description No project permission, a credential the route does not serve (`handoff_requires_token`), or another refusal named in `error`. */
            403: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["WorkspaceHandoffError"];
                };
            };
            /** @description No such thread or handoff for this caller (`handoff_not_found`). */
            404: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["WorkspaceHandoffError"];
                };
            };
            /** @description `handoff_not_in_cloud`: the cloud executor does not own the thread. */
            409: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["WorkspaceHandoffError"];
                };
            };
            426: components["responses"]["ClientUpgradeRequired"];
            500: components["responses"]["500"];
            /** @description A dependency is unavailable (`handoff_unavailable`); retry with the same body. */
            503: {
                headers: {
                    "Retry-After"?: string;
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["WorkspaceHandoffError"];
                };
            };
        };
    };
    getWorkspaceHandoff: {
        parameters: {
            query?: never;
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                /** @description The Local work thread's conversation UUID, lowercase canonical. */
                conversation_uuid: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description The state. */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["WorkspaceHandoffState"];
                };
            };
            /** @description A malformed body (`invalid_handoff`), or an `X-Client-Version` that does not parse. */
            400: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["WorkspaceHandoffError"] | components["schemas"]["InvalidClientVersionError"];
                };
            };
            401: components["responses"]["401"];
            /** @description No project permission, a credential the route does not serve (`handoff_requires_token`), or another refusal named in `error`. */
            403: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["WorkspaceHandoffError"];
                };
            };
            /** @description No such thread or handoff for this caller (`handoff_not_found`). */
            404: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["WorkspaceHandoffError"];
                };
            };
            426: components["responses"]["ClientUpgradeRequired"];
            500: components["responses"]["500"];
            /** @description A dependency is unavailable (`handoff_unavailable`); retry with the same body. */
            503: {
                headers: {
                    "Retry-After"?: string;
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["WorkspaceHandoffError"];
                };
            };
        };
    };
    eraseWorkspaceHandoff: {
        parameters: {
            query?: never;
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                /** @description The Local work thread's conversation UUID, lowercase canonical. */
                conversation_uuid: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description The thread is LOCAL. */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["WorkspaceHandoffErased"];
                };
            };
            /** @description A malformed body (`invalid_handoff`), or an `X-Client-Version` that does not parse. */
            400: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["WorkspaceHandoffError"] | components["schemas"]["InvalidClientVersionError"];
                };
            };
            401: components["responses"]["401"];
            /** @description No project permission, a credential the route does not serve (`handoff_requires_token`), or another refusal named in `error`. */
            403: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["WorkspaceHandoffError"];
                };
            };
            /** @description No such thread or handoff for this caller (`handoff_not_found`). */
            404: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["WorkspaceHandoffError"];
                };
            };
            /** @description `stale_epoch`: the state changed under the call; retry. */
            409: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["WorkspaceHandoffError"];
                };
            };
            426: components["responses"]["ClientUpgradeRequired"];
            500: components["responses"]["500"];
            /** @description A dependency is unavailable (`handoff_unavailable`); retry with the same body. */
            503: {
                headers: {
                    "Retry-After"?: string;
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["WorkspaceHandoffError"];
                };
            };
        };
    };
    markNotificationSeen: {
        parameters: {
            query?: never;
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                notification_id: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description The notification, now seen. */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["Notification"];
                };
            };
            /** @description An invalid id, or a notification that is not the caller's. */
            400: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["NotificationErrorResponse"] | components["schemas"]["InvalidClientVersionError"];
                };
            };
            401: components["responses"]["401"];
            403: components["responses"]["403"];
            426: components["responses"]["ClientUpgradeRequired"];
            /** @description The write failed. */
            500: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["NotificationErrorResponse"];
                };
            };
        };
    };
    deleteNotification: {
        parameters: {
            query?: never;
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                notification_id: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Deleted. */
            204: {
                headers: {
                    [name: string]: unknown;
                };
                content?: never;
            };
            /** @description An invalid id, a notification that is not the caller's, or a native client version that does not parse (invalid_client_version). */
            400: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["NotificationErrorResponse"] | components["schemas"]["InvalidClientVersionError"];
                };
            };
            401: components["responses"]["401"];
            403: components["responses"]["403"];
            426: components["responses"]["ClientUpgradeRequired"];
            /** @description The write failed. */
            500: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["NotificationErrorResponse"];
                };
            };
        };
    };
    listNotifications: {
        parameters: {
            query?: {
                /** @description Incremental sync (ADR-0025 WP6). Empty or `0` is a full sync; otherwise the `next_cursor` of a previous notification delta of the same user. */
                changes_since?: string;
                event_type?: string;
                limit?: number;
                offset?: number;
                only_new?: boolean;
                only_total?: boolean;
                search?: string;
                /** @description One of the notification's own fields; default `created_at`. */
                sort_by?: string;
                /** @description `asc` or `desc` (default). */
                sort_order?: string;
            };
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description The page or delta. */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["NotificationListing"];
                };
            };
            /** @description An invalid query (`{ok, error}`), or a refused delta request (`invalid_sync_cursor`, `invalid_sync_request`, `invalid_limit`). */
            400: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["NotificationErrorResponse"] | components["schemas"]["SyncCursorError"] | components["schemas"]["InvalidClientVersionError"];
                };
            };
            /** @description Not authenticated. */
            401: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["NotificationErrorResponse"];
                };
            };
            403: components["responses"]["403"];
            410: components["responses"]["SyncCursorExpired"];
            426: components["responses"]["ClientUpgradeRequired"];
            /** @description The read failed. */
            500: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["NotificationErrorResponse"];
                };
            };
        };
    };
    markNotificationsSeen: {
        parameters: {
            query?: never;
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["NotificationBulkSeenRequest"];
            };
        };
        responses: {
            /** @description How many rows changed. */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": {
                        /** Format: int64 */
                        updated: number;
                    };
                };
            };
            /** @description An invalid body. */
            400: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["NotificationErrorResponse"] | components["schemas"]["InvalidClientVersionError"];
                };
            };
            401: components["responses"]["401"];
            403: components["responses"]["403"];
            426: components["responses"]["ClientUpgradeRequired"];
            /** @description The write failed. */
            500: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["NotificationErrorResponse"];
                };
            };
        };
    };
    deleteNotifications: {
        parameters: {
            query?: never;
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        requestBody: {
            content: {
                "application/json": components["schemas"]["NotificationBulkDeleteRequest"];
            };
        };
        responses: {
            /** @description How many rows were deleted. */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": {
                        /** Format: int64 */
                        deleted: number;
                    };
                };
            };
            /** @description An invalid body, or a native client version that does not parse (invalid_client_version). */
            400: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["NotificationErrorResponse"] | components["schemas"]["InvalidClientVersionError"];
                };
            };
            401: components["responses"]["401"];
            403: components["responses"]["403"];
            426: components["responses"]["ClientUpgradeRequired"];
            /** @description The write failed. */
            500: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["NotificationErrorResponse"];
                };
            };
        };
    };
    getMonitoringNotice: {
        parameters: {
            query?: never;
            header?: never;
            path: {
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Whether chat history of the project may be scored */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["MonitoringNotice"];
                };
            };
            /** @description A bad project id */
            400: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ErrorResponse"];
                };
            };
            401: components["responses"]["401"];
            403: components["responses"]["403"];
        };
    };
    listProjects: {
        parameters: {
            query?: {
                /** @description Presence-only flag. The handler ignores the value, so `check_public_role=false` also switches the check on. */
                check_public_role?: boolean;
                /** @description The public project, for `check_public_role`. Without it the check hides nothing. */
                public_project_id?: string;
            };
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Accessible projects */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ProjectWithGroups"][];
                };
            };
            400: components["responses"]["InvalidClientVersion"];
            401: components["responses"]["401"];
            426: components["responses"]["ClientUpgradeRequired"];
        };
    };
    getClientSecuritySignal: {
        parameters: {
            query?: never;
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                /** @description The signal's event id (the `event_id` of its `elitea.audit.v1` envelope). Never a blocked-notice reference. An id the caller's partition does not hold answers 404. */
                signal_id: components["parameters"]["SecuritySignalId"];
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description The signal */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["SecuritySignalDetail"];
                };
            };
            400: components["responses"]["400"];
            401: components["responses"]["401"];
            403: components["responses"]["403"];
            /** @description No signal with this id */
            404: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ErrorResponse"];
                };
            };
            426: components["responses"]["ClientUpgradeRequired"];
            /** @description The ledger cannot be read (no database) */
            503: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ErrorResponse"];
                };
            };
        };
    };
    getCurrentAuthor: {
        parameters: {
            query?: never;
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path?: never;
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Author profile */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    /**
                     * @example {
                     *       "id": "00000000-0000-4000-8000-001000000042",
                     *       "name": "Example User",
                     *       "email": "example.user@example.test",
                     *       "avatar": "",
                     *       "description": "",
                     *       "personal_project_id": "a5d409dc-e3ff-4e37-a40d-b39455c0483f"
                     *     }
                     */
                    "application/json": components["schemas"]["SocialAuthorProfile"];
                };
            };
            400: components["responses"]["400"];
            401: components["responses"]["401"];
            426: components["responses"]["ClientUpgradeRequired"];
        };
    };
    pinEntity: {
        parameters: {
            query?: never;
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                entity_id: string;
                entity_type: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Pinned or updated the shared project pin */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["OkResponse"];
                };
            };
            /** @description An unknown entity type, an invalid id, or a native client version that does not parse (invalid_client_version). */
            400: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ErrorResponse"] | components["schemas"]["InvalidClientVersionError"];
                };
            };
            401: components["responses"]["401"];
            403: components["responses"]["403"];
            404: components["responses"]["404"];
            426: components["responses"]["ClientUpgradeRequired"];
            /** @description Pin storage failed */
            500: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ErrorResponse"];
                };
            };
            /** @description Pin storage or project authorization is unavailable */
            503: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ErrorResponse"];
                };
            };
        };
    };
    unpinEntity: {
        parameters: {
            query?: never;
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path: {
                entity_id: string;
                entity_type: string;
                /** @description Project identifier (extracted from URL path) */
                project_id: components["parameters"]["ProjectId"];
            };
            cookie?: never;
        };
        requestBody?: never;
        responses: {
            /** @description Removed the shared pin or confirmed it is absent */
            200: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["OkResponse"];
                };
            };
            /** @description An unknown entity type, an invalid id, or a native client version that does not parse (invalid_client_version). */
            400: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ErrorResponse"] | components["schemas"]["InvalidClientVersionError"];
                };
            };
            401: components["responses"]["401"];
            403: components["responses"]["403"];
            404: components["responses"]["404"];
            426: components["responses"]["ClientUpgradeRequired"];
            /** @description Unpin storage failed */
            500: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ErrorResponse"];
                };
            };
            /** @description Pin storage or project authorization is unavailable */
            503: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ErrorResponse"];
                };
            };
        };
    };
    reportClientError: {
        parameters: {
            query?: never;
            header?: {
                /** @description The native client's version, MAJOR.MINOR.PATCH with an optional -prerelease (ADR-0025 decision 5). Judged only for a caller authenticated by a native access token (and on the native token endpoint): below the minimum answers 426, a value that does not parse answers 400. Ignored for every other caller. */
                "X-Client-Version"?: components["parameters"]["XClientVersion"];
            };
            path?: never;
            cookie?: never;
        };
        requestBody: {
            content: {
                /**
                 * @example {
                 *       "error_class": "TypeError",
                 *       "message": "Cannot read properties of undefined (reading 'id')",
                 *       "stack": "TypeError: Cannot read properties of undefined (reading 'id')\n    at ChatBox (https://app.example.com/assets/index-3f2a9c4e.js:120:15)",
                 *       "app_version": "1.4.0",
                 *       "platform": "web",
                 *       "os_version": "18.2",
                 *       "route": "/chat/:conversationId",
                 *       "support_reference": "0123456789abcdef0123456789abcdef",
                 *       "level": "errors",
                 *       "breadcrumbs": [
                 *         {
                 *           "type": "navigation",
                 *           "at": "2026-12-07T10:00:00Z",
                 *           "route": "/chat/:conversationId"
                 *         },
                 *         {
                 *           "type": "request",
                 *           "at": "2026-12-07T10:00:01Z",
                 *           "method": "POST",
                 *           "route": "/api/v2/chat/:id",
                 *           "status": 500,
                 *           "code": "rate_limited"
                 *         }
                 *       ]
                 *     }
                 */
                "application/json": components["schemas"]["ClientErrorReport"];
            };
        };
        responses: {
            /** @description Accepted; `dropped_fields` fields failed the server's checks. */
            202: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    /**
                     * @example {
                     *       "accepted": true,
                     *       "dropped_fields": 0
                     *     }
                     */
                    "application/json": components["schemas"]["ClientErrorReportAccepted"];
                };
            };
            /** @description `telemetry_invalid_report`: not one report object, a required field absent or not a string, or an unknown `level`; or, for a native client, `X-Client-Version` does not parse. */
            400: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ClientTelemetryError"];
                };
            };
            401: components["responses"]["401"];
            /** @description `telemetry_forbidden` (no client kind, or the kind's policy is forbidden) or `telemetry_level_not_allowed`. */
            403: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ClientTelemetryError"];
                };
            };
            /** @description `telemetry_report_too_large`: the body is over 16 KiB. */
            413: {
                headers: {
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ClientTelemetryError"];
                };
            };
            426: components["responses"]["ClientUpgradeRequired"];
            /** @description `telemetry_rate_limited`: too many reports this minute. */
            429: {
                headers: {
                    /** @description Seconds until a report is accepted again. */
                    "Retry-After"?: number;
                    [name: string]: unknown;
                };
                content: {
                    "application/json": components["schemas"]["ClientTelemetryError"];
                };
            };
        };
    };
}
