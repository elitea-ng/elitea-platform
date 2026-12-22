import { describe, expect, it } from 'vitest';

import {
  buildDefaultModuleUpdate,
  DEFAULT_MODULE_ORDER,
  defaultModuleKey,
  enabledDefaultModules,
  isDefaultModuleOn,
  seedableDefaultModules,
} from './defaultModules';

describe('Default Modules keys (#3716)', () => {
  it('uses v1’s personalization keys: default_<tool>_enabled for chats, default_agent_<tool>_enabled for agents', () => {
    expect(defaultModuleKey('ask_user', 'chat')).toBe('default_ask_user_enabled');
    expect(defaultModuleKey('ask_user', 'agent')).toBe('default_agent_ask_user_enabled');
    // Agent & Pipeline Builder is stored under v1's current name, not the old switch's key, which applied to nothing.
    expect(defaultModuleKey('internal_mcp', 'chat')).toBe('default_elitea_builder_enabled');
    expect(defaultModuleKey('internal_mcp', 'agent')).toBe('default_agent_elitea_builder_enabled');
  });

  it('lists v1’s modules in v1’s order, without the ones this platform has no module for', () => {
    expect(DEFAULT_MODULE_ORDER).toEqual([
      'image_generation', 'data_analysis', 'internal_mcp', 'ask_user', 'planner', 'pyodide', 'swarm', 'lazy_tools_mode',
    ]);
  });
});

describe('reading the defaults', () => {
  const author = {
    personalization: {
      default_ask_user_enabled: true,
      default_planner_enabled: false,
      default_agent_planner_enabled: true,
      default_pyodide_enabled: 'yes',
      default_web_search_enabled: true,
    },
  };

  it('counts a stored value; an absent key is off outside the chat core tools', () => {
    expect(isDefaultModuleOn(author, 'ask_user', 'chat')).toBe(true);
    expect(isDefaultModuleOn(author, 'ask_user', 'agent')).toBe(false);
    expect(isDefaultModuleOn(author, 'pyodide', 'chat')).toBe(false);
    expect(isDefaultModuleOn({}, 'internal_mcp', 'chat')).toBe(false);
    // A value the old standalone switch stored does not switch the module on for new chats.
    expect(isDefaultModuleOn({ personalization: { default_internal_mcp_enabled: true } }, 'internal_mcp', 'chat')).toBe(false);
    expect(isDefaultModuleOn(undefined, 'ask_user', 'chat')).toBe(false);
  });

  it.each(['ask_user', 'pyodide'])('%s is on for new chats until the person saves a value (issue 4109)', (tool) => {
    const saved = (value: unknown) => ({ personalization: { [defaultModuleKey(tool, 'chat')]: value } });
    expect(isDefaultModuleOn({}, tool, 'chat')).toBe(true);
    expect(isDefaultModuleOn({ personalization: { persona: 'concise' } }, tool, 'chat')).toBe(true);
    expect(isDefaultModuleOn(saved(true), tool, 'chat')).toBe(true);
    expect(isDefaultModuleOn(saved(false), tool, 'chat')).toBe(false);
    // A new agent starts with neither.
    expect(isDefaultModuleOn({}, tool, 'agent')).toBe(false);
  });

  it('answers each surface’s modules, and none the section does not list', () => {
    expect(enabledDefaultModules(author, 'chat')).toEqual(['ask_user']);
    expect(enabledDefaultModules(author, 'agent')).toEqual(['planner']);
  });

  it('seeds only modules the deployment offers and can run', () => {
    const offered = [
      { name: 'ask_user', available: true },
      { name: 'swarm', available: false },
    ];
    expect(seedableDefaultModules(['ask_user', 'swarm', 'internal_mcp'], offered)).toEqual(['ask_user']);
  });
});

describe('buildDefaultModuleUpdate', () => {
  it('carries every other personalization key and the profile fields forward', () => {
    // The PUT replaces the whole blob: a body with only this key would erase the persona.
    const author = {
      name: 'Ann',
      description: 'desc',
      avatar: 'a.png',
      personalization: { persona: 'concise', default_planner_enabled: true },
    };
    expect(buildDefaultModuleUpdate(author, 'default_ask_user_enabled', true)).toEqual({
      name: 'Ann',
      description: 'desc',
      avatar: 'a.png',
      personalization: { persona: 'concise', default_planner_enabled: true, default_ask_user_enabled: true },
    });
  });

  it('sends no profile field the read did not have', () => {
    expect(buildDefaultModuleUpdate({}, 'default_agent_ask_user_enabled', false)).toEqual({
      personalization: { default_agent_ask_user_enabled: false },
    });
  });
});
