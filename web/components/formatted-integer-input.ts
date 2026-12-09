import { LitElement, css, html, nothing } from 'lit'
import { customElement, property, state } from 'lit/decorators.js'

const formatter = new Intl.NumberFormat('no')
const nonDigits = /\D/g
// A trailing ",5" or ".50" is a decimal; "1.200.000" is digit grouping.
const decimalPart = /[.,]\d{1,2}$/

function format(value: number | undefined): string {
  return value === undefined ? '' : formatter.format(value)
}

function isDark(): boolean {
  return document.documentElement.classList.contains('dark')
}

/**
 * A whole-number input that shows its value grouped ("1 000 000") and submits
 * plain digits under its `name`. It lives in a shadow root so a Datastar patch
 * of the page cannot morph away what it rendered, and it takes the page's
 * stylesheet and dark mode so the caller styles it with the same classes as
 * any other input.
 */
@customElement('formatted-integer-input')
export class FormattedIntegerInput extends LitElement {
  static formAssociated = true
  static styles = css`
    :host {
      display: block;
    }
  `

  @property({ type: String }) name = ''
  @property({ type: String }) label = ''
  @property({ type: String }) labelClass = ''
  @property({ type: String }) inputClass = ''
  @property({ type: Number }) max = 1e16
  @property({ type: String }) value = ''
  @property({ type: Boolean, reflect: true }) disabled = false

  @state() private displayValue = ''
  @state() private dark = isDark()

  private internals = this.attachInternals()
  private parsedValue: number | undefined = undefined
  private disableFormatting = false
  private themeObserver = new MutationObserver(() => {
    this.dark = isDark()
  })

  connectedCallback() {
    super.connectedCallback()
    this.themeObserver.observe(document.documentElement, {
      attributes: true,
      attributeFilter: ['class'],
    })
  }

  disconnectedCallback() {
    super.disconnectedCallback()
    this.themeObserver.disconnect()
  }

  protected willUpdate(changed: Map<string, unknown>) {
    if (!changed.has('value')) return
    const parsed = parseInt(this.value, 10)
    this.setParsed(isNaN(parsed) ? undefined : parsed)
    this.displayValue = format(this.parsedValue)
  }

  // The form entry is always the plain number, whatever the input shows.
  private setParsed(parsed: number | undefined) {
    this.parsedValue = parsed
    this.internals.setFormValue(parsed === undefined ? '' : String(parsed))
  }

  private handleBlur() {
    this.disableFormatting = false
    this.displayValue = format(this.parsedValue)
  }

  private handleKeyDown(event: KeyboardEvent) {
    // Named keys (Backspace, arrows, Tab, Enter...) and shortcuts such as
    // copy, paste and reload insert nothing; only a typed character is checked.
    if (event.key.length > 1 || event.ctrlKey || event.metaKey || event.altKey) return
    if (!/^[0-9]$/.test(event.key)) event.preventDefault()
  }

  private handleInput(event: Event) {
    const input = event.target as HTMLInputElement
    const rawInput = input.value
    const cleanedInput = rawInput.replace(decimalPart, '').replace(nonDigits, '')
    let parsed: number | undefined = parseInt(cleanedInput, 10)
    if (parsed > this.max) {
      input.value = this.displayValue
      return
    }
    if (isNaN(parsed)) parsed = undefined

    this.setParsed(parsed)

    // E.g. changing 10 000 to 20 000: no grouping while a leading 0 is typed.
    if (cleanedInput.startsWith('0')) {
      this.displayValue = rawInput
      return
    }

    const isDeleting = rawInput.length < this.displayValue.length
    const isEmptyOrSingle = rawInput.length <= 1

    // Regrouping while deleting throws the cursor to the end of the input.
    if (isDeleting) this.disableFormatting = true
    // An emptied input or a single digit left has no cursor to protect.
    if (isEmptyOrSingle) this.disableFormatting = false

    if (this.disableFormatting) {
      // Keep what the user typed: the same text written back leaves the
      // cursor where it is.
      this.displayValue = rawInput
      return
    }

    this.displayValue = format(parsed)
  }

  protected render() {
    return html`
      <link
        rel="stylesheet"
        href=${(document.getElementById('tailwindcss') as HTMLLinkElement | null)?.href ?? nothing}
      />
      <div class=${this.dark ? 'dark' : ''}>
        ${this.label ? html`<label class=${this.labelClass} for="n">${this.label}</label>` : nothing}
        <input
          id="n"
          type="text"
          inputmode="numeric"
          autocomplete="off"
          class=${this.inputClass}
          ?disabled=${this.disabled}
          aria-disabled=${this.disabled ? 'true' : 'false'}
          .value=${this.displayValue}
          @keydown=${this.handleKeyDown}
          @input=${this.handleInput}
          @blur=${this.handleBlur}
        />
      </div>
    `
  }
}
