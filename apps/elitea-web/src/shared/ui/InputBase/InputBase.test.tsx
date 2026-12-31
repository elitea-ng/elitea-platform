import type { ComponentProps } from 'react';

import Autocomplete from '@mui/material/Autocomplete';
import MuiInputBase from '@mui/material/InputBase';
import TextField from '@mui/material/TextField';
import userEvent from '@testing-library/user-event';
import { afterEach, describe, expect, it, vi } from 'vitest';

import { markupOf, renderWithTheme } from '../lib/testTheme';
import { InputBase } from '.';

describe('InputBase', () => {
  it('renders a plain string label via the native TextField label', () => {
    const { getByLabelText } = renderWithTheme(
      <InputBase
        label="Name"
        value=""
        onChange={() => {}}
      />,
    );
    expect(getByLabelText('Name')).toBeInTheDocument();
  });

  it('propagates onChange from the underlying input', async () => {
    const user = userEvent.setup();
    const onChange = vi.fn();
    const { getByLabelText } = renderWithTheme(
      <InputBase
        label="Name"
        value=""
        onChange={onChange}
      />,
    );
    await user.type(getByLabelText('Name'), 'a');
    expect(onChange).toHaveBeenCalled();
  });

  it('renders a single-line input when no expand config is given', () => {
    const { getByLabelText } = renderWithTheme(
      <InputBase
        label="Name"
        value=""
        onChange={() => {}}
      />,
    );
    expect(getByLabelText('Name').tagName).toBe('INPUT');
  });

  it('renders a multiline textarea when expand config is given', () => {
    const { getByLabelText } = renderWithTheme(
      <InputBase
        label="Description"
        value=""
        onChange={() => {}}
        expand={{ minRows: 2, maxRows: 6 }}
      />,
    );
    expect(getByLabelText('Description').tagName).toBe('TEXTAREA');
  });

  it('renders the info-icon tooltip next to a string label when tooltipDescription is set', () => {
    const { container } = renderWithTheme(
      <InputBase
        label="Name"
        tooltipDescription="Helper text"
        value=""
        onChange={() => {}}
      />,
    );
    expect(container.querySelector('svg')).not.toBeNull();
  });

  it('does not show the actions toolbar without actions.enabled', () => {
    const { queryByRole } = renderWithTheme(
      <InputBase
        label="Name"
        value="hello"
        onChange={() => {}}
        actions={{ forceShow: true }}
      />,
    );
    expect(queryByRole('button')).toBeNull();
  });

  it('shows the actions toolbar when forced (no real hover needed)', () => {
    const { getByRole } = renderWithTheme(
      <InputBase
        label="Name"
        value="hello"
        onChange={() => {}}
        actions={{ enabled: true, forceShow: true }}
      />,
    );
    expect(getByRole('button', { name: 'Copy to clipboard' })).toBeInTheDocument();
  });

  it('actions.offsetY moves the toolbar up for a field whose label row sits higher (issue 2001)', () => {
    const top = (offsetY?: number): string => {
      const view = renderWithTheme(
        <InputBase label="Name" value="x" onChange={() => {}} actions={{ enabled: true, forceShow: true, ...(offsetY !== undefined ? { offsetY } : {}) }} />,
      );
      const toolbar = view.getByRole('button', { name: 'Copy to clipboard' }).parentElement as HTMLElement;
      const result = getComputedStyle(toolbar).top;
      view.unmount();
      return result;
    };
    expect(top(-1)).not.toBe(top());
  });

  it('shows the actions toolbar on real mouse hover', async () => {
    const user = userEvent.setup();
    const { getByRole, queryByRole, container } = renderWithTheme(
      <InputBase
        label="Name"
        value="hello"
        onChange={() => {}}
        actions={{ enabled: true }}
      />,
    );
    expect(queryByRole('button')).toBeNull();
    // eslint-disable-next-line @typescript-eslint/no-non-null-assertion
    await user.hover(container.firstElementChild!);
    expect(getByRole('button', { name: 'Copy to clipboard' })).toBeInTheDocument();
  });

  describe('copy action', () => {
    afterEach(() => {
      vi.restoreAllMocks();
    });

    /**
     * `userEvent.setup()` unconditionally installs its own
     * `navigator.clipboard` stub (`attachClipboardStubToView`, called from
     * `setup.js`) — a real `EventTarget`-based object, not `undefined` and
     * not something a plain `Object.defineProperty(navigator, 'clipboard',
     * ...)` survives (verified: writing the mock BEFORE `userEvent.setup()`
     * gets silently clobbered the moment `setup()` runs, so the button
     * click that follows calls userEvent's stub, not the test's mock —
     * `writeText` reports zero calls despite the click firing correctly).
     * Spying on the already-installed stub's own `writeText` method, AFTER
     * `setup()`, works with the framework instead of fighting it.
     */
    function spyOnClipboardWriteText() {
      return vi.spyOn(navigator.clipboard, 'writeText');
    }

    it('writes the current value to the clipboard and reports success via onCopy', async () => {
      const user = userEvent.setup();
      const writeText = spyOnClipboardWriteText().mockResolvedValue(undefined);
      const onCopy = vi.fn();
      const { getByRole } = renderWithTheme(
        <InputBase
          label="Name"
          value="hello world"
          onChange={() => {}}
          actions={{ enabled: true, forceShow: true }}
          onCopy={onCopy}
        />,
      );
      await user.click(getByRole('button', { name: 'Copy to clipboard' }));
      expect(writeText).toHaveBeenCalledWith('hello world');
      await vi.waitFor(() => {
        expect(onCopy).toHaveBeenCalledWith('hello world');
      });
    });

    it('reports the error via onCopy when the clipboard write rejects', async () => {
      const user = userEvent.setup();
      const failure = new Error('denied');
      spyOnClipboardWriteText().mockRejectedValue(failure);
      const onCopy = vi.fn();
      const { getByRole } = renderWithTheme(
        <InputBase
          label="Name"
          value="hello"
          onChange={() => {}}
          actions={{ enabled: true, forceShow: true }}
          onCopy={onCopy}
        />,
      );
      await user.click(getByRole('button', { name: 'Copy to clipboard' }));
      await vi.waitFor(() => {
        expect(onCopy).toHaveBeenCalledTimes(1);
      });
      // `.toBe` (reference equality), not `toHaveBeenCalledWith` — the
      // rejection reason IS `failure` itself (no cloning/serialisation
      // happens on the `.then(_, onRejected)` path), and asserting via
      // reference is exact where a deep-equality matcher would also have
      // to account for `Error.stack`, which differs run to run.
      expect(onCopy.mock.calls[0]?.[0]).toBe('hello');
      expect(onCopy.mock.calls[0]?.[1]).toBe(failure);
    });
  });

  it('toggles between minRows and maxRows when the expand button is clicked', async () => {
    const user = userEvent.setup();
    const { getByRole } = renderWithTheme(
      <InputBase
        label="Description"
        value="hello"
        onChange={() => {}}
        expand={{ minRows: 2, maxRows: 8, collapsed: true }}
        actions={{ enabled: true, forceShow: true }}
      />,
    );
    expect(getByRole('button', { name: 'Expand field' })).toBeInTheDocument();
    await user.click(getByRole('button', { name: 'Expand field' }));
    expect(getByRole('button', { name: 'Collapse field' })).toBeInTheDocument();
    await user.click(getByRole('button', { name: 'Collapse field' }));
    expect(getByRole('button', { name: 'Expand field' })).toBeInTheDocument();
  });

  it('defaults the collapsed row count to 3 when expand.minRows is not given', async () => {
    // Exercises the `expand.minRows ?? 3` fallback (both the initial-state
    // computation and the toggle callback's own copy of it) — MUI's
    // autosizing textarea manages height via inline style, not an
    // observable `rows` attribute, so this asserts on behaviour (the field
    // stays interactive across the round trip) rather than a row count.
    const user = userEvent.setup();
    const { getByRole, getByLabelText } = renderWithTheme(
      <InputBase
        label="Description"
        value="hello"
        onChange={() => {}}
        expand={{ maxRows: 8, collapsed: true }}
        actions={{ enabled: true, forceShow: true }}
      />,
    );
    expect(getByRole('button', { name: 'Expand field' })).toBeInTheDocument();
    await user.click(getByRole('button', { name: 'Expand field' }));
    expect(getByRole('button', { name: 'Collapse field' })).toBeInTheDocument();
    await user.click(getByRole('button', { name: 'Collapse field' }));
    expect(getByRole('button', { name: 'Expand field' })).toBeInTheDocument();
    expect(getByLabelText('Description')).toBeInTheDocument();
  });

  it('positions the actions toolbar differently when there is no label', () => {
    const { getByRole } = renderWithTheme(
      <InputBase
        value="hello"
        onChange={() => {}}
        actions={{ enabled: true, forceShow: true }}
      />,
    );
    // No accessible name assertion needed here — the label-less field itself
    // is a separate, pre-existing a11y concern (`shared/ui`'s TextField
    // passthrough already lets a caller supply `slotProps.htmlInput['aria-label']`
    // for exactly this case); this test only exercises the toolbar's
    // hasLabel=false positioning branch.
    expect(getByRole('button', { name: 'Copy to clipboard' })).toBeInTheDocument();
  });

  it('calls onFullScreen when the full-screen action is clicked', async () => {
    const user = userEvent.setup();
    const onFullScreen = vi.fn();
    const { getByRole } = renderWithTheme(
      <InputBase
        label="Name"
        value="hello"
        onChange={() => {}}
        actions={{ enabled: true, forceShow: true }}
        onFullScreen={onFullScreen}
      />,
    );
    await user.click(getByRole('button', { name: 'Full screen view' }));
    expect(onFullScreen).toHaveBeenCalledTimes(1);
  });

  it('does not offer the expand action when actions.showExpand is false', () => {
    const { queryByRole } = renderWithTheme(
      <InputBase
        label="Name"
        value="hello"
        onChange={() => {}}
        expand={{ minRows: 2, maxRows: 8 }}
        actions={{ enabled: true, forceShow: true, showExpand: false }}
      />,
    );
    expect(queryByRole('button', { name: 'Expand field' })).toBeNull();
  });

  it('keeps the outlined label link when the caller passes its own slotProps', () => {
    const { getByLabelText } = renderWithTheme(
      <InputBase
        outlined
        label="Instructions"
        value=""
        onChange={() => {}}
        slotProps={{ inputLabel: { shrink: true }, htmlInput: { maxLength: 40 } }}
      />,
    );
    const field = getByLabelText('Instructions');
    expect(field).toHaveAttribute('aria-labelledby');
    expect(field).toHaveAttribute('maxlength', '40');
  });
});

/** The promise of the two shapes: a screen that moves onto them from MUI keeps its field as it is. */
describe('InputBase, the shapes that draw the MUI field', () => {
  const noop = () => {};
  type Extra = Omit<ComponentProps<typeof TextField>, 'variant' | 'multiline' | 'minRows' | 'maxRows' | 'select' | 'children' | 'onCopy'>;
  const cases: Record<string, Extra> = {
    plain: {},
    empty: { value: '' },
    'small, full width': { size: 'small', fullWidth: true },
    'with a helper text': { helperText: 'Project members see this name' },
    error: { error: true, helperText: 'Taken' },
    required: { required: true },
    disabled: { disabled: true },
    'dense margin': { margin: 'dense' },
    'a number with limits and a test id': { type: 'number', slotProps: { htmlInput: { min: 1, max: 9, 'data-testid': 'n' } } },
    'the label up': { value: '', placeholder: 'Analyst', slotProps: { inputLabel: { shrink: true } } },
    'its own width': { sx: { maxWidth: '16rem' } },
  };

  it.each(Object.entries(cases))('framed is the TextField: %s', (_, extra) => {
    expect(markupOf(<InputBase shape="framed" label="Name" value="Analyst" onChange={noop} {...extra} />)).toBe(
      markupOf(<TextField label="Name" value="Analyst" onChange={noop} {...extra} />),
    );
  });

  it.each([
    ['no rows given', {}],
    ['three rows at least', { minRows: 3 }],
    ['two to five rows', { minRows: 2, maxRows: 5 }],
  ])('framed with expand is the multiline TextField: %s', (_, expand) => {
    expect(markupOf(<InputBase shape="framed" label="Text" value="One" onChange={noop} expand={expand} />)).toBe(
      markupOf(<TextField label="Text" value="One" onChange={noop} multiline {...expand} />),
    );
  });

  it('bare is the MUI InputBase, with its attributes in slotProps.htmlInput', () => {
    const own = { value: 'Thread', onChange: noop, error: true, fullWidth: true, placeholder: 'Name', sx: { flex: 1 } };
    const input = { 'aria-label': 'Thread name', 'data-testid': 'rename', maxLength: 64 };
    expect(markupOf(<InputBase shape="bare" {...own} slotProps={{ htmlInput: input }} />)).toBe(
      markupOf(<MuiInputBase {...own} inputProps={input} />),
    );
  });

  it('bare takes its accessible name from the label and draws none', () => {
    const { getByRole, queryByText } = renderWithTheme(
      <InputBase shape="bare" label="Thread name" value="" onChange={noop} />,
    );
    expect(getByRole('textbox', { name: 'Thread name' })).toBeInTheDocument();
    expect(queryByText('Thread name')).toBeNull();
  });

  it('hands the input to inputRef in both shapes', () => {
    const framed = vi.fn();
    const bare = vi.fn();
    renderWithTheme(
      <>
        <InputBase shape="framed" label="Name" value="" onChange={noop} inputRef={framed} />
        <InputBase shape="bare" label="Thread" value="" onChange={noop} inputRef={bare} />
      </>,
    );
    expect(framed).toHaveBeenCalledWith(expect.any(HTMLInputElement));
    expect(bare).toHaveBeenCalledWith(expect.any(HTMLInputElement));
  });

  it('works in renderInput of an Autocomplete: the same field, and typing finds an option', async () => {
    const own = { options: ['Analyst', 'Editor'], openOnFocus: true };
    expect(markupOf(<Autocomplete {...own} renderInput={(params) => <InputBase shape="framed" {...params} label="Agent" />} />)).toBe(
      markupOf(<Autocomplete {...own} renderInput={(params) => <TextField {...params} label="Agent" />} />),
    );
    const user = userEvent.setup();
    const onChange = vi.fn();
    const { getByRole } = renderWithTheme(
      <Autocomplete
        {...own}
        onChange={(_, value) => void onChange(value)}
        renderInput={(params) => <InputBase shape="framed" {...params} label="Agent" />}
      />,
    );
    await user.type(getByRole('combobox', { name: 'Agent' }), 'edi');
    await user.click(getByRole('option', { name: 'Editor' }));
    expect(onChange).toHaveBeenCalledWith('Editor');
    expect(getByRole('combobox', { name: 'Agent' })).toHaveValue('Editor');
  });

  it('refuses the props that a shape does not draw', () => {
    // @ts-expect-error the toolbar belongs to the field with no shape
    const toolbar = <InputBase shape="framed" label="Name" actions={{ enabled: true }} />;
    // @ts-expect-error the framed shape has its label in the border already
    const outlined = <InputBase shape="framed" label="Name" outlined />;
    // @ts-expect-error a bare field draws no helper text
    const helper = <InputBase shape="bare" label="Name" helperText="Taken" />;
    expect([toolbar, outlined, helper]).toHaveLength(3);
  });
});
