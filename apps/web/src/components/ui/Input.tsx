export function Input({
  label,
  value,
  onChange,
  onBlur,
  required = true,
  type = 'text',
  autoComplete,
  disabled,
  placeholder,
}: {
  label: string
  value: string
  onChange: (v: string) => void
  onBlur?: () => void
  required?: boolean
  type?: string
  autoComplete?: string
  disabled?: boolean
  placeholder?: string
}) {
  return (
    <label className="block text-sm">
      <span className="mb-1.5 block text-sm font-medium text-gray-700 dark:text-gray-300">{label}</span>
      <input
        type={type}
        autoComplete={autoComplete}
        disabled={disabled}
        placeholder={placeholder}
        required={required}
        value={value}
        onChange={(e) => onChange(e.target.value)}
        onBlur={() => onBlur?.()}
        className="panel-field w-full rounded-lg px-3 py-2 outline-none focus:border-brand-400 focus:ring-2 focus:ring-brand-500/20"
      />
    </label>
  )
}
