/**
 * Checks a phone number typed by the user. WhatsApp needs the international
 * format: country code first, no leading 0. Spaces, dashes, brackets and "+"
 * are fine. Returns an error text, or undefined if the number is fine.
 */
export function validatePhone(input: string): string | undefined {
  const digits = input.replace(/\D/g, "");
  if (digits.length === 0) return "Enter your phone number";
  if (digits.startsWith("0")) return "Start with the country code, not with 0 (for example +49)";
  if (digits.length < 7) return "The number is too short";
  if (digits.length > 15) return "The number is too long";
  return undefined;
}
