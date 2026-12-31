// Quick search over pages and settings, opened with Ctrl+K or from the sidebar.
//
// Data flow: the shell passes the targets that the admin may open; the palette only filters them
// and reports the choice. It matches the English and the translated name, because admins often
// remember one while the UI shows the other. Items of the submenus are listed like settings, with the
// submenu as their parent.
import { SearchOutlined } from '@ant-design/icons';
import { Empty, Input, Modal, Typography } from 'antd';
import { useId, useState } from 'react';
import type { KeyboardEvent, ReactNode } from 'react';
import { useI18n } from '../i18n';
import type { MessageKey } from '../i18n';

export interface PaletteItem {
  /** Hash of the page, optionally with a section. */
  target: string;
  label: MessageKey;
  /** Page that contains the setting, if the item is not a page itself. */
  parent?: MessageKey;
  icon: ReactNode;
  /** Further names by which the item is found, such as settings inside of a section. */
  keywords?: readonly MessageKey[];
}

interface CommandPaletteProps {
  items: PaletteItem[];
  onSelect: (target: string) => void;
  onClose: () => void;
}

/** A dialog with a search box and a list that the arrow keys move through. */
export function CommandPalette({ items, onSelect, onClose }: CommandPaletteProps) {
  const { t } = useI18n();
  const listId = useId();
  const [query, setQuery] = useState('');
  const [active, setActive] = useState(0);

  const words = query.toLowerCase().split(/\s+/).filter(Boolean);
  const matches = (text: string) => words.every((word) => text.toLowerCase().includes(word));
  const ownText = ({ target, label, keywords = [] }: PaletteItem) =>
    [target, ...[label, ...keywords].flatMap((name) => [name, t(name)])].join(' ');
  // Settings that only match through the name of their page come last.
  const found = [
    ...items.filter((item) => matches(ownText(item))),
    ...items.filter(
      (item) =>
        item.parent && !matches(ownText(item)) && matches(`${ownText(item)} ${item.parent} ${t(item.parent)}`),
    ),
  ];

  const handleKey = (event: KeyboardEvent) => {
    // Enter and arrows belong to the input method while it composes a character.
    if (event.nativeEvent.isComposing) return;
    if (event.key === 'ArrowDown' || event.key === 'ArrowUp') {
      event.preventDefault();
      if (found.length === 0) return;
      const step = event.key === 'ArrowDown' ? 1 : -1;
      const next = (active + step + found.length) % found.length;
      setActive(next);
      document.getElementById(`${listId}-${next}`)?.scrollIntoView({ block: 'nearest' });
    } else if (event.key === 'Enter' && found[active]) {
      event.preventDefault();
      onSelect(found[active].target);
    }
  };

  return (
    <Modal open title={t('Quick search')} footer={null} onCancel={onClose} style={{ top: 80 }}>
      <Input
        autoFocus
        allowClear
        prefix={<SearchOutlined />}
        placeholder={t('Jump to a page or setting')}
        value={query}
        role="combobox"
        aria-expanded
        aria-controls={listId}
        aria-activedescendant={found[active] ? `${listId}-${active}` : undefined}
        aria-label={t('Quick search')}
        onChange={(event) => {
          setQuery(event.target.value);
          setActive(0);
        }}
        onKeyDown={handleKey}
      />
      <div id={listId} role="listbox" style={{ margin: '12px 0', maxHeight: 360, overflowY: 'auto' }}>
        {found.map((item, index) => (
          <div
            key={item.target}
            id={`${listId}-${index}`}
            role="option"
            aria-selected={index === active}
            onMouseEnter={() => setActive(index)}
            onClick={() => onSelect(item.target)}
            style={{
              display: 'flex',
              gap: 12,
              padding: '8px 12px',
              borderRadius: 6,
              cursor: 'pointer',
              background: index === active ? 'rgba(22, 119, 255, 0.35)' : undefined,
            }}
          >
            {item.icon}
            <span style={{ flex: 1 }}>{t(item.label)}</span>
            {item.parent && <Typography.Text type="secondary">{t(item.parent)}</Typography.Text>}
          </div>
        ))}
        {found.length === 0 && <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={t('Nothing found')} />}
      </div>
      <Typography.Text type="secondary">{t('Arrow keys to choose, Enter to open, Esc to close')}</Typography.Text>
    </Modal>
  );
}
