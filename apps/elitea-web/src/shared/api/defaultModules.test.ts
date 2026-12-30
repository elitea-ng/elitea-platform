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

  it('lists the modules in v1’s order, Web search among them', () => {
    expect(DEFAULT_MODULE_ORDER).toEqual([
      'image_generation', 'web_search', 'data_analysis', 'internal_mcp', 'ask_user', 'planner', 'pyodide', 'swarm',
    ]);
  });

  it('keeps v1’s keys for Web search, so a value a person stored there is the one read', () => {
    expect(defaultModuleKey('web_search', 'chat')).toBe('default_web_search_enabled');
    expect(defaultModuleKey('web_search', 'agent')).toBe('default_agent_web_search_enabled');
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

  it('counts only a stored true; an absent key is off', () => {
    expect(isDefaultModuleOn(author, 'ask_user', 'chat')).toBe(true);
    expect(isDefaultModuleOn(author, 'ask_user', 'agent')).toBe(false);
    expect(isDefaultModuleOn(author, 'pyodide', 'chat')).toBe(false);
    expect(isDefaultModuleOn({}, 'internal_mcp', 'chat')).toBe(false);
    // A value the old standalone switch stored does not switch the module on for new chats.
    expect(isDefaultModuleOn({ personalization: { default_internal_mcp_enabled: true } }, 'internal_mcp', 'chat')).toBe(false);
    expect(isDefaultModuleOn(undefined, 'ask_user', 'chat')).toBe(false);
    expect(isDefaultModuleOn({ personalization: [] }, 'ask_user', 'chat')).toBe(false);
  });

  it('answers each surface’s modules, and none the section does not list', () => {
    expect(enabledDefaultModules(author, 'chat')).toEqual(['web_search', 'ask_user']);
    expect(enabledDefaultModules(author, 'agent')).toEqual(['planner']);
  });

  it('is off for everyone who never stored a value for Web search', () => {
    expect(isDefaultModuleOn({ personalization: { default_ask_user_enabled: true } }, 'web_search', 'chat')).toBe(false);
    expect(isDefaultModuleOn({ personalization: { default_web_search_enabled: false } }, 'web_search', 'chat')).toBe(false);
    expect(isDefaultModuleOn({}, 'web_search', 'agent')).toBe(false);
  });

  it('seeds a stored true for Web search once a provider is connected, with no click, and not before', () => {
    const stored = { personalization: { default_web_search_enabled: true, default_agent_web_search_enabled: true } };
    const connected = [{ name: 'web_search', available: true }];
    const notConnected = [{ name: 'web_search', available: false }];
    expect(seedableDefaultModules(enabledDefaultModules(stored, 'chat'), connected)).toEqual(['web_search']);
    expect(seedableDefaultModules(enabledDefaultModules(stored, 'agent'), connected)).toEqual(['web_search']);
    expect(seedableDefaultModules(enabledDefaultModules(stored, 'chat'), notConnected)).toEqual([]);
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
