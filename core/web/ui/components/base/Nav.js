/**
 * Nav Component Module
 */
const navOptionGroup = `
  <div $if="Array.isArray(subitem.options)&&['options','select'].includes(subitem.type??'options')" class="px-2 py-2" role="group" $aria-label="subitem.label">
    <div class="small fw-semibold text-body mb-2" $text="subitem.label"></div>
    <select $if="subitem.type==='select'" class="form-select form-select-sm" $aria-label="subitem.label" $onchange="event.stopPropagation();subitem.bind[subitem.name]=event.target.value">
      <option $each="subitem.options" as="choice" $.selected="(subitem.bind[subitem.name]??subitem.fallback)===choice.value" $value="choice.value" $text="choice.label"></option>
    </select>
    <div $if="subitem.type!=='select'" class="d-flex flex-wrap gap-2">
      <template $each="subitem.options" as="choice">
        <button type="button" class="btn btn-sm btn-link px-2 text-nowrap" $class="(subitem.bind[subitem.name]??subitem.fallback)===choice.value?'bg-primary-subtle text-primary-emphasis fw-semibold':'text-body-secondary'" $aria-pressed="String((subitem.bind[subitem.name]??subitem.fallback)===choice.value)" $onclick="subitem.bind[subitem.name]=choice.value" $text="choice.label"></button>
      </template>
    </div>
  </div>`
const navSettingSwitch = `
  <label $if="subitem.type==='switch'" class="nav-setting-switch d-flex align-items-center justify-content-between gap-3 px-2 py-2">
    <span $text="subitem.label"></span>
    <span class="form-check form-switch m-0"><input class="form-check-input" type="checkbox" role="switch" $bind="subitem.bind[subitem.name]" $onchange="event.stopPropagation()"></span>
  </label>`

globalThis.Component.register('Nav', container => {
	container.state.orientation ??= container.getAttribute('orientation') || (container.hasAttribute('vertical') ? 'vertical' : 'horizontal')
    Object.defineProperty(container,'vertical',{get:()=>['vertical','rail'].includes(container.state.orientation),set:value=>{container.state.orientation=value?'vertical':'horizontal'}})
    container.setOrientation = mode => { if(!['horizontal','vertical','rail','bar'].includes(mode))throw Error('Nav: invalid orientation');if(container.state.orientation!==mode)container.state.orientation=mode }
    container.state.overflowIndices=[]
    container.state.overflowItems=[]
    container.isOverflow = index => container.state.overflowIndices.includes(index)
    container.overflowActive = () => container.state.overflowItems.some(item=>item.name===container.state.value)
    const flatten = items => items.flatMap((item,index)=>item.type==='dropdown'?[{type:'label',name:'group:'+item.name,label:item.label},...(item.items||item.list||[])]:item.type==='fill'?[]:item.type==='label'?[{...item,name:item.name||'label:'+index}]:[item])
    // Keep overflow rows in source order; resizing only hides rows, never rebuilds their identities.
    container.overflowMenu = () => (container.state.list||[]).flatMap((item,index)=>flatten([item]).map((entry,child)=>({item:entry,index,key:index+':'+child})))
    let frame, focusFrame, measuredArea
    const measure = () => {
      if(!container.isConnected)return
      const singleRow=!container.vertical&&container.state.orientation!=='bar'
      const fontSize=parseFloat(getComputedStyle(container).fontSize)
      const tight=container.clientWidth<(container.state.list?.length?16:6)*fontSize
      container.classList.toggle('nav-tight',singleRow&&tight)
      container.classList.toggle('nav-bar-tight',container.state.orientation==='bar'&&tight)
      if(!singleRow){
        if(container.state.overflowIndices.length){container.state.overflowIndices=[];container.state.overflowItems=[]}return
      }
      const area=container.querySelector('[data-nav-items]'),more=container.querySelector('[data-nav-more]')
      if(!area||!more)return
      if(area!==measuredArea){
        if(measuredArea)resize.unobserve(measuredArea)
        resize.observe(area)
        measuredArea=area
      }
      if(!area.clientWidth)return
      const nodes=[...area.children].filter(node=>node.hasAttribute('data-nav-index'))
      const list=container.state.list||[],candidates=[]
      let fixed=0
      for(const node of nodes){
        const index=Number(node.dataset.navIndex), item=list[index]
        if(item?.type==='fill') fixed+=node.querySelector('[slot-id="tools-end"]')?.scrollWidth||0
        else if(item?.keepVisible) fixed+=node.getBoundingClientRect().width
        else candidates.push({index,item,width:node.getBoundingClientRect().width})
      }
      const total=candidates.reduce((sum,item)=>sum+item.width,0)
      const crowded=total+fixed>area.clientWidth
      let room=area.clientWidth-fixed-(crowded?more.getBoundingClientRect().width:0)
      const current=crowded?candidates.find(({item,width})=>item?.type==='button'&&item.name===container.state.value&&width<=room+.5):null
      if(current)room-=current.width
      const over=[]
      for(const entry of candidates){
        if(entry===current)continue
        if(over.length||entry.width>room+.5)over.push(entry.index)
        else room-=entry.width
      }
      const previous = container.state.overflowIndices
      const trigger = more.firstElementChild
      if (JSON.stringify(over) === JSON.stringify(previous)) return
      const focused = document.activeElement
      const inline = nodes.find(node => node.contains(focused))
      const menuEntry = more.contains(focused) ? focused.closest('[data-nav-menu-index]') : null
      const restoreIndex = menuEntry ? Number(menuEntry.dataset.navMenuIndex) : null
      const restoreInline = (menuEntry && !over.includes(restoreIndex)) || (!over.length && focused === trigger)
      let target = restoreInline ? nodes
        .filter(node => menuEntry ? Number(node.dataset.navIndex) === restoreIndex : previous.includes(Number(node.dataset.navIndex)))
        .map(node => node.querySelector('button:not(:disabled), a[href]'))
        .find(Boolean) : null
      if (inline && over.includes(Number(inline.dataset.navIndex))) {
        globalThis.bootstrap?.Dropdown.getInstance(inline.querySelector('[data-bs-toggle=dropdown]'))?.hide()
        target = trigger
      }
      if (!over.length || restoreInline) globalThis.bootstrap?.Dropdown.getInstance(trigger)?.hide()
      container.state.overflowIndices = over
      container.state.overflowItems = flatten(over.map(index => list[index]))
      if (target) {
        cancelAnimationFrame(focusFrame)
        focusFrame = requestAnimationFrame(() => {
          const active = document.activeElement
          if ((active === focused || active === trigger || active === document.body) && target.getClientRects().length && getComputedStyle(target).visibility === 'visible') {
            target.focus({preventScroll:true})
          }
        })
      }
    }
    const schedule=()=>{cancelAnimationFrame(frame);frame=requestAnimationFrame(measure)}
    const resize=new ResizeObserver(schedule);resize.observe(container)
    const mutation=new MutationObserver(schedule);mutation.observe(container,{childList:true,subtree:true,characterData:true})
    const stops=['list','orientation','value'].map(key=>container.state.__watch(key,schedule))
    const stopDensity=globalThis.Bootstrap?.observeDensity?.(container,schedule)
    DOMDisposer.add(container,()=>{cancelAnimationFrame(frame);cancelAnimationFrame(focusFrame);resize.disconnect();mutation.disconnect();stops.forEach(stop=>stop());stopDensity?.();for(const button of container.querySelectorAll('[data-bs-toggle=dropdown]'))globalThis.bootstrap?.Dropdown.getInstance(button)?.dispose()})
    container.reflow=schedule
    schedule()
	container.sm = container.hasAttribute('sm')
	container.iconsOnSmall = container.hasAttribute('icons-on-small')
	container.homepage = container.homepage || container.getAttribute('homepage') || '#'
    container.homeurl = container.homeurl || container.getAttribute('homeurl') || ''
	container.state.openName = container.state.openName || null
	container.state.value = container.state.value || null

	container.addEventListener('bind', e => {
		container.state.value = e.detail
	})

	container.confirmChange = async item => {
		if (item?.changeguard === false) return { allowed: true, discarded: false }
		const source = String(container.changebind || '')
		const changed = source === '*' ? globalThis.State?._exitBlocks > 0 : !!source && globalThis.State?.changes?.[source] === true
		if (!changed) return { allowed: true, discarded: false }
		if (!await globalThis.Dialog?.confirm?.('{#There are unsaved changes. Discard them#}?', { type: 'warning' })) return { allowed: false, discarded: false }
		if (source === '*') {
			for (const key of Object.keys(globalThis.State.changes)) if (globalThis.State.changes[key] === true) globalThis.State.changes[key] = false
		} else globalThis.State.changes[source] = false
		return { allowed: true, discarded: true }
	}
	container.click = async (item, noselect, event) => {
		if(item.disabled)return
		const menuTrigger = (item.closemenu || event?.currentTarget?.closest('.nav-overflow')) && event?.currentTarget?.closest('.dropdown')?.querySelector('[data-bs-toggle="dropdown"]')
		const guard = await container.confirmChange(item)
		if (!guard.allowed) return
		if (menuTrigger) {
			globalThis.bootstrap.Dropdown.getInstance(menuTrigger)?.hide()
			menuTrigger.focus({preventScroll:true})
		}
		const selected = !item.noselect && !noselect
		if (selected) {
			container.state.value = item.name
			container.dispatchEvent(new CustomEvent('change', { detail: item.name, bubbles: false }))
		}
		container.dispatchEvent(new CustomEvent('nav', { detail: { item, name: item.name, selected, discarded: guard.discarded }, bubbles: false }))
	}
	container.clickHome = async () => {
		const guard = await container.confirmChange()
		if (guard.allowed) { if(container.homeurl)location.href=container.homeurl;else location.hash=container.homepage }
	}
	container.clickSubitem = (item,event) => container.click(item, false, event)
	container.toggleGroup = item => {
		container.state.openName = container.state.openName === item.name ? null : item.name
		container.dispatchEvent(new CustomEvent('nav', { detail: { item, name: item.name, open: container.state.openName === item.name, selected: false }, bubbles: false }))
	}
}, globalThis.Util.makeDom(/*html*/`
<div $class="\${this.vertical ? 'd-flex flex-column h-100 align-self-stretch overflow-visible' : 'navbar navbar-expand flex-nowrap position-relative'} bg-transparent \${this.vertical&&this.state.orientation!=='rail'?'px-3':'px-2'} \${this.state.orientation==='bar'?'nav-bar':this.state.orientation==='rail'?'nav-rail':''} \${this.vertical ? 'py-3' : 'py-1'} align-items-center \${this.vertical ? 'align-items-start' : ''}" $style="this.vertical ? 'min-height:0;' : ''">
	<button $if="this.state.brand?.image||this.state.brand?.icon||this.state.brand?.label" type="button" class="btn btn-link nav-brand fw-semibold text-body-emphasis d-flex align-items-center gap-2 flex-shrink-0 px-0 py-1" $class="!this.vertical&&this.state.list?.length?'me-3 me-md-4':''" $aria-label="this.state.brand?.label?'{#Home#}: '+this.state.brand.label:'{#Home#}'" $onclick="this.clickHome()">
        <template $if="this.state?.brand?.image">
                <img $src="this.state.brand.image" $class="\${this.vertical ? 'mb-2' : ''}" style="height:30px;width:auto;max-width:300px">
        </template>
        <template $if="this.state?.brand?.icon">
                <i class="text-primary-emphasis" $class="bi bi-\${this.state.brand.icon} \${this.vertical ? 'mb-2' : ''}"></i>
        </template>
        <template $if="this.state?.brand?.label">
                <span $class="\${this.vertical ? 'mb-2 fw-bold' : ''}" $text="this.state.brand.label"></span>
        </template>
	</button>
	<div data-nav-items $class="d-flex \${this.vertical ? 'w-100 flex-fill flex-column nav-stack' : 'align-items-center flex-fill flex-nowrap'}" $style="this.vertical ? 'min-height:0; overflow-y:auto; overflow-x:visible;' : ''">
		<template $each="this.state?.list || []">
			<div $data-nav-index="index" $data-nav-hidden="this.isOverflow(index)?'true':'false'" $aria-hidden="this.isOverflow(index)?'true':'false'" $class="\${this.vertical ? 'nav nav-pills flex-column w-100 position-relative' : 'navbar-nav nav-entry flex-row align-items-center flex-shrink-0'} \${!this.vertical && item.type==='fill' ? 'flex-fill' : ''}"><template $if="item.type==='slot'"><div $attr="'slot-id=' + item.name"></div></template>
			<template $if="item.type==='fill'"><div slot-id="tools-end" class="d-flex align-items-center justify-content-end flex-shrink-0 ms-auto"></div></template>
			<template $if="item.type==='label'">
				<div $class="\${this.vertical ? 'small text-uppercase text-body-secondary fw-semibold px-2 py-1 mt-2' : 'navbar-text small text-uppercase text-body-secondary fw-semibold px-2'} \${item.class || ''}" $text="item.label"></div>
			</template>
			<template $if="item.type==='button'">
								<button type="button" $disabled="item.disabled" $title="item.label||item.name" $aria-current="this.state.value===item.name?'page':'false'" $aria-label="item.label || item.name" $class="nav-link \${this.state.value===item.name?'active':''} \${this.vertical ? 'w-100 text-start' : ''} \${item.class || ''}" $onclick="this.click(item)">
						<i aria-hidden="true" $if="item.icon" $class="bi bi-\${item.icon}"></i><span $if="item.label" $class="\${this.vertical ? 'text-truncate' : ''} \${this.sm ? 'small' : ''} \${this.iconsOnSmall && !this.vertical && item.icon ? 'd-none d-md-inline' : ''}" $text="item.label"></span><span class="badge rounded-pill text-bg-danger ms-1" $if="item.alertCount" $text="item.alertCount"></span>
				</button>
				</template>
				<template $if="item.type==='dropdown'">
					<template $if="this.vertical">
						<div class="w-100">
							<button type="button" $class="nav-link w-100 text-start d-flex align-items-center justify-content-between \${item.class || ''}" $onclick="this.toggleGroup(item)">
								<span class="d-inline-flex align-items-center">
									<i aria-hidden="true" $if="item.icon" $class="bi bi-\${item.icon}"></i><span class="text-truncate" $text="item.label"></span>
								</span>
								<i $class="bi \${this.state.openName===item.name?'bi-chevron-down':'bi-chevron-right'} small ms-2"></i>
							</button>
							<template $if="this.state.openName===item.name">
								<div class="d-flex flex-column w-100 ps-2 mt-1">
									<template $each="item.items || item.list" as="subitem">
										<template $if="subitem.type==='label'">
											<div $class="small text-uppercase text-body-secondary fw-semibold px-2 py-1 \${subitem.class || ''}" $text="subitem.label"></div>
										</template>
										<template $if="subitem.type==='button'">
											<button type="button" $disabled="subitem.disabled" $aria-current="this.state.value===subitem.name?'page':'false'" $class="nav-link w-100 text-start \${this.state.value===subitem.name?'active':''} \${subitem.class || ''}" $onclick="this.clickSubitem(subitem,event)">
											<i $if="subitem.icon" $class="bi bi-\${subitem.icon} me-2 d-inline-block" style="width:1em;"></i><span $text="subitem.label"></span>
											</button>
										</template>
										<template $if="subitem.type==='switch'">
											<div $class="d-flex align-items-center px-2 py-2 \${subitem.class || ''}">
											<i $if="subitem.icon" $class="bi bi-\${subitem.icon} me-2 d-inline-block" style="width:1em;"></i><span $text="subitem.label"></span><div class="flex-fill"></div>
												<div class="form-switch ms-2"><input class="form-check-input" type="checkbox" $aria-label="subitem.label||subitem.name" $bind="subitem.bind[subitem.name]" $onchange="event.stopPropagation()"></div>
											</div>
										</template>
									</template>
								</div>
							</template>
						</div>
					</template>
					<template $if="!this.vertical">
						<div class="dropdown" $class="item.keepVisible?'nav-fixed-action':''">
							<button type="button" $class="nav-link \${item.caret===false?'nav-icon-action':'dropdown-toggle'} \${item.class || ''}" data-bs-toggle="dropdown" data-bs-auto-close="outside" $aria-label="item.label || item.name">
								<i aria-hidden="true" $if="item.icon" $class="bi bi-\${item.icon}"></i><span $if="item.label" $class="''" $text="item.label"></span>
							</button>
							<div class="dropdown-menu p-2 bg-body shadow" $class="item.align==='start'?'dropdown-menu-start':'dropdown-menu-end'" $style="item.width?'width:'+item.width+'px;z-index:1080':'z-index:1080'">
								<template $each="item.items || item.list" as="subitem">
									<template $if="subitem.type==='label'">
										<div $class="dropdown-header \${subitem.class || ''}" $text="subitem.label"></div>
									</template>
									<template $if="subitem.type==='button'">
										<button type="button" $disabled="subitem.disabled" $aria-current="this.state.value===subitem.name?'page':'false'" $aria-label="subitem.label || subitem.name" $class="dropdown-item \${this.state.value===subitem.name?'active':''} \${subitem.class || ''}" $onclick="this.clickSubitem(subitem,event)">
											<i aria-hidden="true" $if="subitem.icon" $class="bi bi-\${subitem.icon} me-2 d-inline-block" style="width:1em;"></i><span $text="subitem.label"></span>
										</button>
									</template>
									${navSettingSwitch}
                                    ${navOptionGroup}
								</template>
							</div>
						</div>
					</template>
				</template>
			</div>
		</template>

      <div data-nav-more class="dropdown nav-overflow flex-shrink-0" $data-nav-hidden="this.state.overflowIndices.length?'false':'true'" $aria-hidden="this.state.overflowIndices.length?'false':'true'">
       <button type="button" class="btn btn-link" data-bs-toggle="dropdown" data-bs-auto-close="outside" aria-label="{#More navigation#}" aria-expanded="false" $class="this.overflowActive()?'text-primary-emphasis fw-semibold':'text-body'"><i class="bi bi-three-dots" aria-hidden="true"></i></button>
       <div class="dropdown-menu dropdown-menu-end p-2 bg-body shadow">
        <template $each="this.overflowMenu()" as="overflowEntry" key="key"><div $data-nav-menu-index="overflowEntry.index" $.hidden="!this.isOverflow(overflowEntry.index)">
         <div $if="overflowEntry.item.type==='label'" class="dropdown-header" $text="overflowEntry.item.label"></div>
         <button $if="overflowEntry.item.type==='button'" type="button" class="dropdown-item" $class="(this.state.value===overflowEntry.item.name?'active ':'')+(overflowEntry.item.class||'')" $disabled="overflowEntry.item.disabled" $aria-label="overflowEntry.item.label||overflowEntry.item.name" $aria-current="this.state.value===overflowEntry.item.name?'page':'false'" $onclick="this.click(overflowEntry.item,false,event)"><i aria-hidden="true" $if="overflowEntry.item.icon" $class="'bi bi-'+overflowEntry.item.icon+' me-2'"></i><span $text="overflowEntry.item.label||overflowEntry.item.name"></span><span class="badge rounded-pill text-bg-danger ms-1" $if="overflowEntry.item.alertCount" $text="overflowEntry.item.alertCount"></span></button>
         <template $each="[overflowEntry.item]" as="subitem">${navSettingSwitch}${navOptionGroup}</template>
        </div></template>
       </div>
      </div>
	</div>
</div>
`), globalThis.Util.makeDom(/*html*/`<style>
	Nav {min-width:0;min-height:0;max-width:100%;}
    Nav > [hidden] {display:none !important;}
    Nav [data-nav-items] {min-width:0;position:relative;}
    Nav [data-nav-hidden="true"] {position:absolute !important;visibility:hidden;pointer-events:none;inset:0 auto auto -10000px;}
    Nav .nav-entry {width:max-content;}
    Nav .nav-entry:not(.flex-fill) {padding-inline-end:calc(var(--ui-gap,.5rem) + .25rem);}
    Nav .nav-entry:not(:has(~ .nav-entry)) {padding-inline-end:0;}
    Nav .nav-link.nav-icon-action:not(:has(> span)) {justify-content:center;width:2rem;padding-inline:0;}
    Nav .nav-stack {gap:calc(var(--ui-gap,.5rem) + .125rem);}
    Nav [slot-id="tools-end"] {width:max-content;}
    Nav .dropdown-menu {width:max-content;min-width:min(12rem,calc(100vw - 1rem));max-width:min(24rem,calc(100vw - 1rem));}
    Nav .nav-setting-switch .form-check-input {border-color:var(--bs-secondary-color)!important;}
    Nav .nav-overflow .dropdown-menu {max-width:calc(100vw - 1rem);}
    Nav .nav-overflow .dropdown-menu, Nav .nav-fixed-action > .dropdown-menu {max-height:min(70dvh,32rem,calc(100dvh - 4rem));overflow:auto;overscroll-behavior:contain;}
    Nav.nav-tight .nav-brand {margin-inline-end:.25rem!important;max-inline-size:40%;overflow-wrap:anywhere;}
    Nav.nav-tight .nav-brand:has(> i) {min-inline-size:min-content;}
    Nav.nav-tight .nav-brand:has(> i,> img) > span {display:none;}
    Nav.nav-tight .nav-brand img {max-width:100%;}
    Nav.nav-tight .nav-entry:not(.flex-fill) {padding-inline-end:.25rem;}
    Nav.nav-tight .nav-link:has(> i), Nav.nav-tight > [data-nav-sidebar-toggle], Nav.nav-tight [data-nav-more] > .btn, Nav.nav-tight .nav-fixed-action > .btn {padding-inline:.125rem;}
    Nav.nav-tight > [data-nav-sidebar-toggle] {margin-inline-end:.25rem!important;}
    @media(max-width:575.98px) {
      Nav.navbar [data-nav-items]:has(.nav-fixed-action), Nav.navbar .nav-fixed-action {position:static;}
      Nav.navbar .nav-fixed-action > .dropdown-menu-end[data-bs-popper] {left:auto;right:auto;inset-inline-end:.5rem;}
    }
    Nav.nav-rail .nav-link > span {display:none;}
    Nav.nav-rail .nav-link {justify-content:center;}
    Nav.nav-bar [data-nav-items] {width:100%;align-items:stretch!important;}
    Nav.nav-bar .nav-entry {flex:1 1 0%;width:auto;min-width:0;padding-inline-end:0!important;}
    Nav.nav-bar .nav-link {flex-direction:column;gap:.125rem;width:100%;height:100%;padding-inline:var(--ui-tool-space);}
    Nav.nav-bar .nav-link > span {font-size:.8em;white-space:normal;overflow-wrap:anywhere;text-align:center;}
    Nav.nav-bar-tight, Nav.nav-bar-tight .nav-link {padding-inline:0!important;}
    Nav.nav-bar [data-nav-more] {display:none;}
    Nav .nav-link {white-space:nowrap;color:var(--bs-secondary-color);}
    Nav .nav-link:hover, Nav .nav-link:focus-visible {color:var(--bs-emphasis-color);}
    Nav .nav-link.active, Nav .nav-pills .nav-link.active, Nav .dropdown-item.active {
		background: rgba(var(--bs-secondary-rgb), .18);
		color: var(--bs-primary-text-emphasis);
		font-weight: 600;
	}
	Nav .nav-link.active, Nav .nav-pills .nav-link.active, Nav .navbar-nav .nav-link.active {color:var(--bs-primary-text-emphasis) !important;}
	Nav .nav-link { display:flex;align-items:center;gap:var(--ui-gap,.5rem);border-radius: .5rem; font-size:var(--ui-item-font,1rem);padding:var(--ui-item-y,.5rem) var(--ui-item-x,1rem); }
	Nav .dropdown-item.active { border-radius: .375rem; }
</style>`))
