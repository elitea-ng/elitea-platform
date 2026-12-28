# Every web page follows the server's public project

What changed: the web app used to decide "is this the public project" in many places, most of them against the build-time `VITE_PUBLIC_PROJECT_ID`. All of them now read the server's `public_project_id` (from `platform_settings`, the value of `ELITEA_AI_PROJECT_ID`) first and use `VITE_PUBLIC_PROJECT_ID` only as the fallback when the server cannot be asked. A test fails the build when a new direct read of the build-time value appears. Three places (the chat participant pickers, the participant status check and the new-participant card) read `import.meta.env` and so never saw the configured id; they now use the same answer.

Who is affected: a deployment where `ELITEA_AI_PROJECT_ID` and `VITE_PUBLIC_PROJECT_ID` name different projects. The Helm chart already refuses such a values file (`platform.aiProjectId` fills both). On a hand-written compose or manifest the pages now follow `ELITEA_AI_PROJECT_ID`.

What to do: make the two variables name the same project. After the upgrade to GUIDs both hold the GUID of the project. Nothing else changes; the API, the database and the permission checks are untouched. The e2e stack now uses project 99 (`e2e-public`) for both, and project 1 is a private project there.
