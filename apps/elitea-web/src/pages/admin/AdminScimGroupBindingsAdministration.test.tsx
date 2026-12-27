/**
 * The SCIM group binding editor: the administration target (ADR-0059 R4.4b,
 * issue 2622).
 *
 *  1. A caller the server says may bind (a holder of identity.sso.trust.manage)
 *     picks `llm_manager`; the save names the mode, sends no project, and
 *     waits for the critical dialog.
 *  2. `super_admin` and `admin` are listed disabled with the reason.
 *  3. A caller without the permission sees no administration target, and an
 *     existing administration binding opens read-only for them.
 *  4. An edit of an administration binding sends its mode, so the server
 *     never reads it as a move to a project.
 */
import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { HttpResponse, http } from "msw";
import { afterEach, beforeEach, describe, expect, it } from "vitest";

import { configureGeneratedClient, resetGeneratedClient } from "@/shared/api/generated/mutator";
import { server } from "@/test/setup";

import { AdminScimGroupBindingsEditor } from "./AdminScimGroupBindingsEditor";
import { confirmDangerousAction } from "./__tests__/dangerousDialog";
import { renderAdminRoute } from "./__tests__/testRouter";

const ROLES = [
  { name: "super_admin", display_name: "Global administrator", bindable: false, code: "top_role", reason: "never" },
  { name: "admin", display_name: "Platform administrator", bindable: false, code: "top_role", reason: "never" },
  { name: "llm_manager", display_name: "LLM manager", bindable: true, code: "", reason: "" },
  { name: "llm_admin", display_name: "", bindable: false, code: "custom_role", reason: "custom" },
];

const ADMIN_BINDING = {
  id: "8",
  display_name: "LLM Managers",
  mode: "administration",
  project_id: null,
  role_name: "llm_manager",
  members: [],
};

let writes: { method: string; url: string; body: unknown }[] = [];

function serve(mayBind: boolean, bindings: unknown[] = []): void {
  server.use(
    http.get("*/admin/scim_group_bindings/administration/administration_roles", () =>
      HttpResponse.json({
        caller_may_bind: mayBind,
        caller_refusal_code: mayBind ? "" : "scim_admin_binding_trust_required",
        roles: ROLES,
      }),
    ),
    http.get("*/admin/scim_group_bindings/administration", () =>
      HttpResponse.json({ bindings, total: bindings.length, limit: 100, offset: 0 }),
    ),
    http.get("*/admin/projects/administration", () =>
      HttpResponse.json({ rows: [{ id: '00000012-0000-4000-8001-000000000000', name: "Platform" }], total: 1 }),
    ),
    http.post("*/admin/scim_group_bindings/administration", async ({ request }) => {
      writes.push({ method: "POST", url: request.url, body: await request.json() });
      return HttpResponse.json({ binding: ADMIN_BINDING }, { status: 201 });
    }),
    http.put("*/admin/scim_group_bindings/administration/*", async ({ request }) => {
      writes.push({ method: "PUT", url: request.url, body: await request.json() });
      return HttpResponse.json({ binding: ADMIN_BINDING });
    }),
  );
}

beforeEach(() => {
  writes = [];
  configureGeneratedClient({ baseUrl: "/api/v2" });
});

afterEach(() => {
  resetGeneratedClient();
});

async function chooseAdministrationTarget(user: ReturnType<typeof userEvent.setup>): Promise<void> {
  await user.click(await screen.findByLabelText("The group gives"));
  await user.click(await screen.findByRole("option", { name: "An administration role" }));
  await user.click(await screen.findByLabelText("Administration role"));
}

describe("Admin › SCIM group bindings › administration role", () => {
  it("lets a holder of the trust permission bind a group to llm_manager", async () => {
    serve(true);
    const user = userEvent.setup();
    renderAdminRoute(<AdminScimGroupBindingsEditor />);

    await user.click(await screen.findByTestId("admin-scim-group-bindings-add"));
    await user.type(screen.getByTestId("admin-scim-binding-name"), "LLM Managers");
    await chooseAdministrationTarget(user);
    await user.click(await screen.findByTestId("admin-scim-binding-admin-role-llm_manager"));
    await user.click(screen.getByTestId("admin-scim-binding-save"));

    // The critical dialog first: no write before it is confirmed.
    const dialog = await screen.findByTestId("admin-dangerous-dialog");
    expect(within(dialog).getByTestId("admin-dangerous-level")).toHaveTextContent("Critical action");
    expect(dialog).toHaveTextContent("administration role llm_manager across the deployment");
    expect(writes).toHaveLength(0);
    await confirmDangerousAction(user, "LLM Managers");

    await waitFor(() => expect(writes).toHaveLength(1));
    expect(writes[0]?.method).toBe("POST");
    expect(writes[0]?.body).toEqual({
      display_name: "LLM Managers",
      mode: "administration",
      role_name: "llm_manager",
      reason_code: "incident",
      reason: "ticket 42",
    });
  });

  it("shows super_admin and admin disabled with the reason", async () => {
    serve(true);
    const user = userEvent.setup();
    renderAdminRoute(<AdminScimGroupBindingsEditor />);

    await user.click(await screen.findByTestId("admin-scim-group-bindings-add"));
    await chooseAdministrationTarget(user);
    for (const name of ["super_admin", "admin"]) {
      const option = await screen.findByTestId(`admin-scim-binding-admin-role-${name}`);
      expect(option).toHaveAttribute("aria-disabled", "true");
      expect(option).toHaveTextContent("A group never gives this role");
    }
    expect(screen.getByTestId("admin-scim-binding-admin-role-llm_admin")).toHaveTextContent(
      "Only a built-in role can be bound",
    );
    expect(screen.getByTestId("admin-scim-binding-admin-role-llm_manager")).not.toHaveAttribute("aria-disabled");
  });

  it("offers no administration target to a caller without the trust permission", async () => {
    serve(false, [ADMIN_BINDING]);
    const user = userEvent.setup();
    renderAdminRoute(<AdminScimGroupBindingsEditor />);

    await user.click(await screen.findByTestId("admin-scim-group-bindings-add"));
    await screen.findByTestId("admin-scim-binding-name");
    expect(screen.queryByLabelText("The group gives")).toBeNull();
    expect(screen.queryByLabelText("Administration role")).toBeNull();
    await user.click(screen.getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.queryByTestId("admin-scim-binding-dialog")).toBeNull());

    // An existing administration binding opens read-only.
    const row = await screen.findByTestId("admin-scim-group-binding-8");
    await user.click(within(row).getByRole("button", { name: /^Edit:/ }));
    expect(await screen.findByTestId("admin-scim-binding-admin-locked")).toHaveTextContent("llm_manager");
    expect(screen.getByTestId("admin-scim-binding-save")).toBeDisabled();
  });

  it("says the roles could not be read, rather than locking the binding, when the listing fails", async () => {
    serve(true, [ADMIN_BINDING]);
    server.use(
      http.get("*/admin/scim_group_bindings/administration/administration_roles", () =>
        HttpResponse.json({ error: "down" }, { status: 500 }),
      ),
    );
    const user = userEvent.setup();
    renderAdminRoute(<AdminScimGroupBindingsEditor />);

    const row = await screen.findByTestId("admin-scim-group-binding-8");
    await user.click(within(row).getByRole("button", { name: /^Edit:/ }));
    expect(await screen.findByTestId("admin-scim-binding-admin-failed")).toBeInTheDocument();
    expect(screen.queryByTestId("admin-scim-binding-admin-locked")).toBeNull();
    expect(screen.getByTestId("admin-scim-binding-save")).toBeDisabled();
  });

  it("sends the mode when a holder edits an administration binding", async () => {
    serve(true, [ADMIN_BINDING]);
    const user = userEvent.setup();
    renderAdminRoute(<AdminScimGroupBindingsEditor />);

    const row = await screen.findByTestId("admin-scim-group-binding-8");
    await user.click(within(row).getByRole("button", { name: /^Edit:/ }));
    await waitFor(() => expect(screen.getByTestId("admin-scim-binding-save")).toBeEnabled());
    await user.click(screen.getByTestId("admin-scim-binding-save"));
    await confirmDangerousAction(user, "LLM Managers");

    await waitFor(() => expect(writes).toHaveLength(1));
    expect(writes[0]?.method).toBe("PUT");
    expect(writes[0]?.url).toContain("/admin/scim_group_bindings/administration/8");
    expect(writes[0]?.body).toMatchObject({ mode: "administration", role_name: "llm_manager" });
    expect(writes[0]?.body).not.toHaveProperty("project_id");
  });
});
