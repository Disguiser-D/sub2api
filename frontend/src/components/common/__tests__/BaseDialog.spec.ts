import { describe, expect, it } from 'vitest'
import { mount } from '@vue/test-utils'
import BaseDialog from '../BaseDialog.vue'

function mountDialog(show = true) {
  return mount(BaseDialog, {
    props: {
      show,
      title: 'Dialog'
    },
    slots: {
      default: '<div>content</div>'
    },
    attachTo: document.body,
    global: {
      stubs: {
        Teleport: true,
        Transition: false,
        Icon: true
      }
    }
  })
}

describe('BaseDialog', () => {
  it('keeps body locked until all open dialogs are closed', async () => {
    const first = mountDialog()
    const second = mountDialog()

    expect(document.body.classList.contains('modal-open')).toBe(true)

    await first.setProps({ show: false })
    expect(document.body.classList.contains('modal-open')).toBe(true)

    await second.setProps({ show: false })
    expect(document.body.classList.contains('modal-open')).toBe(false)

    first.unmount()
    second.unmount()
  })
})
