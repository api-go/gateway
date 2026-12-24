/** A one-row tool area with opt-in, measured overflow. */
const ToolbarOverflow = {
  attach(root) {
    const records = new Map()
    let group, dropdown, menu, frame, contentWidth

    const measure = () => {
      const nextGroup = root.querySelector('[data-toolbar-group]')
      if (!nextGroup?.isConnected) return
      if (group !== nextGroup) {
        if (group) resize.unobserve(group)
        group = nextGroup
        records.clear()
        dropdown = document.createElement('div')
        dropdown.className = (group.dataset.toolbarGroup === 'up' ? 'dropup' : 'dropdown') + ' toolbar-overflow flex-shrink-0'
        dropdown.hidden = true
        dropdown.innerHTML = '<button type="button" class="btn btn-sm btn-link text-body-secondary" data-bs-toggle="dropdown" data-bs-auto-close="outside" aria-label="{#More tools#}" aria-expanded="false"><i class="bi bi-three-dots-vertical" aria-hidden="true"></i></button><div class="dropdown-menu dropdown-menu-end p-2"></div>'
        menu = dropdown.lastElementChild
        group.append(dropdown)
        resize.observe(group)
        DOMDisposer.add(dropdown, () => bootstrap.Dropdown.getInstance(dropdown.firstElementChild)?.dispose())
      }
      for (const [item, anchor] of records) {
        if (!item.isConnected || anchor.parentNode !== group) {
          anchor.remove()
          records.delete(item)
        }
      }
      for (const item of group.querySelectorAll(':scope > [data-toolbar-item]')) {
        if (records.has(item)) continue
        const anchor = document.createComment('toolbar item')
        item.before(anchor)
        records.set(item, anchor)
      }

      const items = [...records.keys()].sort((a, b) => records.get(a).compareDocumentPosition(records.get(b)) & Node.DOCUMENT_POSITION_FOLLOWING ? -1 : 1)
      const gap = parseFloat(getComputedStyle(group).columnGap) || 0
      const fixed = [...group.children].filter(item => item !== dropdown && !item.matches('[data-toolbar-item],template,.visually-hidden') && item.getClientRects().length)
      const fixedWidth = fixed.reduce((width, item) => width + (parseFloat(getComputedStyle(item).minWidth) || item.getBoundingClientRect().width), 0)

      dropdown.hidden = false
      menu.classList.add('toolbar-measuring')
      const widths = items.map(item => Math.max(item.getBoundingClientRect().width, item.scrollWidth))
      menu.classList.remove('toolbar-measuring')

      let keep = items.length
      let required = fixedWidth + widths.reduce((sum, width) => sum + width, 0) + gap * Math.max(0, fixed.length + keep - 1)
      const measuredWidth = Math.ceil(required)
      if (contentWidth !== measuredWidth) {
        contentWidth = measuredWidth
        root.dispatchEvent(new CustomEvent('toolbarwidth', { detail: contentWidth }))
      }
      if (required > group.clientWidth + .5) {
        required += dropdown.getBoundingClientRect().width + gap
        while (keep && required > group.clientWidth + .5) required -= widths[--keep] + gap
      }
      const focused = document.activeElement
      const trigger = dropdown.firstElementChild
      const restoreFocus = focused === trigger && keep === items.length
      const restored = restoreFocus ? items.filter(item => item.parentNode === menu) : []
      items.forEach((item, index) => {
        if (index < keep && item.parentNode !== group) records.get(item).after(item)
        if (index >= keep && menu.children[index - keep] !== item) menu.insertBefore(item, menu.children[index - keep] || null)
      })
      if (keep === items.length) bootstrap.Dropdown.getInstance(trigger)?.hide()
      dropdown.hidden = keep === items.length
      if (restoreFocus) {
        const controls = 'button, input, select, textarea, a[href], [tabindex]'
        const target = [...restored, ...fixed].flatMap(item => [item, ...item.querySelectorAll(controls)]).find(control =>
          control.tabIndex >= 0 && !control.matches(':disabled, [aria-disabled="true"]') && control.getClientRects().length
        )
        target?.focus()
      } else if (focused !== document.activeElement && items.some(item => item.contains(focused))) {
        if (focused.getClientRects().length && !focused.closest('.dropdown-menu:not(.show)')) focused.focus()
        else trigger.focus()
      }
    }

    const schedule = () => {
      cancelAnimationFrame(frame)
      frame = requestAnimationFrame(measure)
    }
    const resize = new ResizeObserver(schedule)
    const mutation = new MutationObserver(schedule)
    resize.observe(root)
    mutation.observe(root, { childList: true, characterData: true, subtree: true })
    schedule()
    DOMDisposer.add(root, () => {
      resize.disconnect()
      mutation.disconnect()
      cancelAnimationFrame(frame)
    })
  }
}

Component.register('Toolbar', container => ToolbarOverflow.attach(container), Util.makeDom(`
<div class="ui-toolbar d-flex align-items-center flex-shrink-0 gap-2 px-3">
  <div slot-id="tools" data-toolbar-group class="d-flex align-items-center flex-fill gap-2"></div>
  <div slot-id="actions" data-toolbar-actions class="d-flex align-items-center flex-shrink-0 gap-2"></div>
</div>`), Util.makeDom(`
<style>
 Toolbar.ui-toolbar {min-width:0;padding-block:var(--ui-tool-space,.5rem);}
 Toolbar.ui-toolbar, .ui-toolbar.ui-toolbar-sized, .ui-toolbar.ui-toolbar-footer {min-block-size:calc(2.375rem + 2 * var(--ui-tool-space,.5rem));padding-block:calc(var(--ui-tool-space,.5rem) - .5px);border-color:var(--bs-border-color-translucent)!important;}
 Toolbar > [data-toolbar-group], Toolbar > [data-toolbar-actions] {min-block-size:2rem;}
 Toolbar > :empty {display:none!important;}
 [data-toolbar-group] {min-width:0;}
 [data-toolbar-group] > .flex-fill {min-width:4.25rem;}
 [data-toolbar-group] [data-toolbar-item] {flex:0 0 auto;width:max-content;max-width:100%;}
 .toolbar-overflow[hidden] {display:none!important;}
 .toolbar-overflow .dropdown-menu.show,.toolbar-overflow .toolbar-measuring {display:flex;flex-direction:column;gap:.5rem;min-width:max-content;}
 .toolbar-overflow .toolbar-measuring:not(.show) {visibility:hidden;pointer-events:none;}
</style>`))
