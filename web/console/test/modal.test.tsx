import { useState } from "react";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { FormDrawer, Modal } from "../src/components/Modal";

let root: HTMLElement;

beforeEach(() => {
  root = document.createElement("div");
  root.id = "root";
  document.body.append(root);
});

afterEach(() => root.remove());

function ModalFixture() {
  const [open, setOpen] = useState(false);
  return (
    <>
      <button type="button" onClick={() => setOpen(true)}>Open dialog</button>
      {open && (
        <Modal
          title="Edit project"
          onClose={() => setOpen(false)}
          footer={<button type="button">Save project</button>}
        >
          <label htmlFor="project-name">Project name</label>
          <input id="project-name" />
        </Modal>
      )}
    </>
  );
}

function FormFixture({ pending = false, canSubmit = true, onSubmit = () => {} }) {
  const [open, setOpen] = useState(false);
  return (
    <>
      <button type="button" onClick={() => setOpen(true)}>Open form</button>
      {open && (
        <FormDrawer
          title="New project"
          submitLabel="Create"
          canSubmit={canSubmit}
          pending={pending}
          error={null}
          onSubmit={onSubmit}
          onClose={() => setOpen(false)}
        >
          <input aria-label="Name" />
        </FormDrawer>
      )}
    </>
  );
}

function open(name: string): HTMLElement {
  const opener = screen.getByRole("button", { name });
  opener.focus();
  fireEvent.click(opener);
  return opener;
}

describe("Modal", () => {
  it("traps the focus, makes the page inert, closes on Escape, and restores the focus", async () => {
    render(<ModalFixture />, { container: root });
    const opener = open("Open dialog");

    const dialog = await screen.findByRole("dialog", { name: "Edit project" });
    const close = screen.getByRole("button", { name: "Close dialog" });
    const save = screen.getByRole("button", { name: "Save project" });
    expect(dialog.getAttribute("aria-modal")).toBe("true");
    expect(root.inert).toBe(true);
    expect(root.getAttribute("aria-hidden")).toBe("true");
    expect(document.activeElement).toBe(screen.getByLabelText("Project name"));

    save.focus();
    fireEvent.keyDown(document, { key: "Tab" });
    expect(document.activeElement).toBe(close);
    close.focus();
    fireEvent.keyDown(document, { key: "Tab", shiftKey: true });
    expect(document.activeElement).toBe(save);

    fireEvent.keyDown(document, { key: "Escape" });
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(root.inert).toBe(false);
    expect(root.hasAttribute("aria-hidden")).toBe(false);
    expect(document.activeElement).toBe(opener);
  });
});

describe("FormDrawer", () => {
  it("starts in the first field and returns to the button that opened it", () => {
    render(<FormFixture />, { container: root });
    const opener = open("Open form");
    expect(document.activeElement).toBe(screen.getByLabelText("Name"));
    fireEvent.keyDown(document, { key: "Escape" });
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(document.activeElement).toBe(opener);
  });

  it("submits on Enter, but not while the form is incomplete", () => {
    const onSubmit = vi.fn();
    const { rerender } = render(<FormFixture canSubmit={false} onSubmit={onSubmit} />, { container: root });
    open("Open form");
    const form = screen.getByLabelText("Name").closest("form")!;
    fireEvent.submit(form);
    expect(onSubmit).not.toHaveBeenCalled();
    rerender(<FormFixture onSubmit={onSubmit} />);
    fireEvent.submit(form);
    expect(onSubmit).toHaveBeenCalledOnce();
  });

  it("stays open while it is being sent", () => {
    const onSubmit = vi.fn();
    render(<FormFixture pending onSubmit={onSubmit} />, { container: root });
    open("Open form");
    fireEvent.keyDown(document, { key: "Escape" });
    fireEvent.click(screen.getByRole("button", { name: "Close dialog" }));
    fireEvent.submit(screen.getByLabelText("Name").closest("form")!);
    expect(screen.getByRole("dialog")).toBeTruthy();
    expect(onSubmit).not.toHaveBeenCalled();
  });
});
