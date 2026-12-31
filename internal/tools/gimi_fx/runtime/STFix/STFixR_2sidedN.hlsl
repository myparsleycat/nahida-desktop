// v30: generic two-sided character PS variant. The game's back-face UV switch constant differs per shader
// (cb0[258].w Layla 73fdd5f7, [257] Lauma ae605987, [256] Vodyanitsa 1b970f69) -> index passed in x166 ($\STFix\uvcb).
// STFix R capture for character PS 73fdd5f797eba6a3 (same input signature; game VS kept).
// Writes trmap R of the front-most surface (depth EQUAL against the fake depth).
Texture2D<float4> trmap : register(t69);
Texture1D<float4> IniParams : register(t120);
cbuffer cb0 : register(b0) { float4 cb0[306]; }

void main(float4 v0 : SV_Position0, float4 v1 : COLOR0, float4 v2 : TEXCOORD0, float4 v3 : TEXCOORD1,
          float4 v4 : TEXCOORD2, float4 v5 : TEXCOORD3, float4 v6 : TEXCOORD4, float4 v7 : TEXCOORD5,
          float4 v8 : TEXCOORD6, float4 v9 : TEXCOORD12, float4 v10 : TEXCOORD13, float4 v11 : TEXCOORD14,
          float4 v12 : TEXCOORD15, uint ff : SV_IsFrontFace0, out float o0 : SV_Target0, out float o1 : SV_Target1)
{
    bool useB = (ff == 0) && (cb0[(uint)IniParams[166].x].w != 0);    // same UV choice as the game shader (2-sided UV)
    float2 uv = useB ? v10.zw : v10.xy;
    uint w, h; trmap.GetDimensions(w, h);
    int2 tc = int2(frac(uv) * float2(w, h));
    o0 = trmap.Load(int3(tc, 0)).x;
    o1 = (IniParams[167].x + 1) / 255.0;          // v31: capture generation tag (which merge owns this pixel)
}
