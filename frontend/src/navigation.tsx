// Sections of the two collapsible submenus, "Panel settings" and "Xray configurations".
//
// Data flow: the shell builds the sidebar and the quick search from these lists, and each page maps
// the same keys to its content. The key type makes a section without content a compile error, so
// menu, search and pages cannot drift apart. A section is addressed as "#<page>/<key>".
import {
  BellOutlined,
  CodeOutlined,
  ControlOutlined,
  GlobalOutlined,
  IdcardOutlined,
  ImportOutlined,
  LinkOutlined,
  MobileOutlined,
  PartitionOutlined,
  ProfileOutlined,
  SafetyCertificateOutlined,
  SaveOutlined,
  SendOutlined,
  SwapOutlined,
} from '@ant-design/icons';
import type { ReactNode } from 'react';
import type { MessageKey } from './i18n';

export interface NavSection<K extends string = string> {
  /** Second part of the hash. Bookmarks depend on it. */
  key: K;
  label: MessageKey;
  icon: ReactNode;
  /** Names of settings inside of the section, by which the quick search finds it as well. */
  keywords?: readonly MessageKey[];
}

export const SETTINGS_SECTIONS = [
  {
    key: 'panel',
    label: 'Panel',
    icon: <ControlOutlined />,
    keywords: ['GitHub updates', 'Secret paths', 'Panel outbound proxy', 'Edge Proxy (Ports 443 / 80)', 'Automatic subdomains'],
  },
  { key: 'account', label: 'Account', icon: <IdcardOutlined />, keywords: ['Two-factor authentication', 'Admin accounts'] },
  { key: 'certificates', label: 'SSL certificates', icon: <SafetyCertificateOutlined />, keywords: ['TLS certificates'] },
  { key: 'backups', label: 'Backups', icon: <SaveOutlined />, keywords: ['Backups & Recovery'] },
  { key: 'telegram', label: 'Telegram bot', icon: <SendOutlined />, keywords: ['Payment reminders'] },
  {
    key: 'notifications',
    label: 'Webhooks & notifications',
    icon: <BellOutlined />,
    keywords: ['Alert routing'],
  },
  { key: 'subscription', label: 'Subscription', icon: <LinkOutlined />, keywords: ['Subscription settings', 'Free plan'] },
  { key: 'formats', label: 'Subscription formats', icon: <MobileOutlined />, keywords: ['Per-app split tunneling', 'Offered formats'] },
  { key: 'balancers', label: 'Balancers', icon: <SwapOutlined />, keywords: ['Allowlist relay failover'] },
  { key: 'import', label: 'Migrate from', icon: <ImportOutlined />, keywords: ['Import / migration'] },
] as const satisfies readonly NavSection[];

export type SettingsSection = (typeof SETTINGS_SECTIONS)[number]['key'];

/** What is left for admins who are limited to some nodes; the API refuses them the other settings. */
export const SCOPED_SETTINGS_SECTIONS = SETTINGS_SECTIONS.filter(({ key }) => key === 'account');

export const XRAY_SECTIONS = [
  { key: 'basic', label: 'Basic', icon: <ProfileOutlined />, keywords: ['Inbounds of the node'] },
  { key: 'balancer', label: 'Balancer', icon: <PartitionOutlined />, keywords: ['Observatory'] },
  { key: 'dns', label: 'DNS', icon: <GlobalOutlined />, keywords: ['Routing presets'] },
  { key: 'advanced', label: 'Advanced template', icon: <CodeOutlined />, keywords: ['Preview Nginx Config', 'Protocols'] },
] as const satisfies readonly NavSection[];

export type XraySection = (typeof XRAY_SECTIONS)[number]['key'];

/** Returns the section with the key, or the first one for an unknown key such as a mistyped link. */
export function findSection<K extends string>(sections: readonly NavSection<K>[], key: string): NavSection<K> {
  return sections.find((section) => section.key === key) ?? sections[0];
}
